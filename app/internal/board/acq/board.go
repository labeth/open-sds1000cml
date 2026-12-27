// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

// Package acq is the SDS1000CML+'s acquisition board: the SRAM capture
// fabric, its FPGA images, the MAX V's panel and DAC words, behind the HAL
// (open-dso-core/hal) the engine's owner loop drives.
//
// Setters stage; Acquirer.Arm commits the staged capture (plan and trigger
// in one sramcapture.Config, the fabric's single arm write). Every method
// that touches the bus runs on the owner goroutine; the lamp word, offset
// and level DACs that other goroutines set are staged and written at the
// owner's commit points (Platform.Service) and, the lamps only, between the
// bursts of a long read.
package acq

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/bus"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// Board is the SDS1000CML+ behind the HAL.
type Board struct {
	mem   Memory // nil without the SRAM fabric (the register-path tests)
	panel panelPort

	profile    hal.Profile
	frontEnd   *frontEndFacet // nil: none attached
	levelGrid  func(src int) hal.Grid
	display    hal.Display
	input      hal.Input
	storage    hal.Storage
	handover   hal.Handover
	extensions []hal.Extension
	session    hal.Session // the board's own stream sessions (session.go); nil: none

	images      ImageSwitcher
	imageLoaded string // the image in use: "" the general one. OWNER; the others read inUse
	inUse       atomic.Pointer[imageInUse]
	imageWanted string // the one last asked for: a load that failed leaves imageNone in use
	reloads     uint64 // image loads, a converter recovery's among them (CheckConverters)

	// acquisition state, owner only
	plan       hal.Plan
	planned    planPart // the configured plan's fields; the trigger's are trig.stagedPart
	stageGen   uint64   // counts the changes of the staged plan or trigger
	armedGen   uint64   // stageGen at the last arm
	armedPlan  hal.Plan // the plan the last arm committed: its record's
	armedFree  bool     // the last arm's trigger ran free (TriggerSpec.FreeRun)
	armedNode  hal.TrigNode
	armedNorm  bool           // the last arm's sweep was not AUTO
	taken      RecordFrontEnd // the front end the last arm captures at (stateFrame)
	takenOK    bool           // taken is one: a capture was armed
	armedPlace triggerPlace   // how the last arm's trigger point is placed on its record
	recStatus  hal.Status     // the halted record's, as Wait reported it
	stopped    bool           // Stop, or a front-end write with nothing armed, since the last arm: the next one is a commit arm
	commitArms int
	lost       func(error) // SetLost
	composed   sramcapture.Config
	composedOK bool // composed is the staged plan and trigger
	state      hal.AcqState
	forced     bool                 // Force since the last Arm: the record is a forced one
	rec        sramcapture.Metadata // the halted record Readout reads
	reading    bool                 // inside a read: Service flushes the lamps only
	yield      func()               // the current read's yield
	progress   func(done, total int)
	trig       trigState
	scratch    readScratch
	cond       condState
	stream     streamState
	roll       rollState
	pk         peakCapture // the stream triggered peak detect captures from (peak_capture.go)
	pkRoom     peakRoom    // and the memory for it
	peak       peakState   // the roll stream on the stream image (roll_stream.go)
	rollStream atomic.Bool // roll streams peak pairs on the stream image (SetRollStream)
	quadOff    atomic.Bool // the one-channel 1 GS/s mode is off (SetOneChannelMode)
	scan       panelScanState
	adc        adcHealth
	tune       Tuning      // the live tuning knobs (tuning.go)
	acMean     acMean      // the channels' means an AC-coupled channel's codes are read from (trigger_ac.go)
	feFails    int         // the front end's writes that failed in a row (writeFrontEnd)
	feDead     atomic.Bool // it was given up, and has answered no write since
	feTried    time.Time   // when it was given up last
	feFault    error       // what the user is to be told of it (TakeFault)
	settledAt  time.Time   // when the last relay, gain or offset write has settled (moved)
	steadyAt   time.Time   // when a capture may start after the last front-end write not waited for yet (settleFrontEnd)
	// armedAt is when the capture was armed, untrigAt the last look at it that
	// found no trigger, preTime its record's part before the trigger (unsettled).
	armedAt, untrigAt time.Time
	preTime           time.Duration

	beatFn    func()                        // the owner's heartbeat (SetBeat); nil: none
	levelDAC  func() (code uint16, ok bool) // the comparator DAC's code from the controllers' level (SetLevelDAC)
	wantTrig  func() hal.TriggerSpec        // the trigger asked for now (SetWantedTrigger)
	dacCode   uint16                        // the comparator code staged last
	dacStaged bool                          // dacCode was staged
	arincAux  atomic.Uint32                 // ARINC 429's slicer codes the last bus trigger programmed
	busErrors atomic.Uint64                 // bus errors counted (NoteBusError)
	timeSvc   atomic.Bool                   // Service times itself (TimeService)
	svcMax    atomic.Int64                  // the longest Service timed, ns

	log   func(string, ...any) // nil: the board says nothing
	clock func() time.Time     // nil: time.Now
	sleep func(time.Duration)  // nil: time.Sleep

	diagMu sync.Mutex
	diag   boardDiag
}

// boardDiag is the board's counters for the status "diag" object.
type boardDiag struct {
	Arms   uint64 `json:"arms"`
	Forces uint64 `json:"forces"`
	Halts  uint64 `json:"halts"`
	// Halts that failed, and arms that met a capture still running.
	HaltsFailed uint64 `json:"halts_failed,omitempty"`
	StillRan    uint64 `json:"still_ran,omitempty"`
	Reads       uint64 `json:"reads"`
	ReadErrs    uint64 `json:"read_errors"`
	Image       string `json:"image"`
	// The converter checks' findings (adc_health.go) and the panel scan's
	// dropped reads (panel_scan.go).
	ADCFault      string  `json:"adc_fault,omitempty"`
	ADCRecoveries int64   `json:"adc_recoveries,omitempty"`
	ADCRecovery   string  `json:"adc_recovery,omitempty"`
	ADCCheckMs    float64 `json:"adc_check_ms,omitempty"`
	PanelRejects  int     `json:"panel_rejects,omitempty"`
}

// Config is what the board is built from.
type Config struct {
	Memory Memory  // the SRAM fabric; nil: none
	Panel  bus.Bus // the CS3 plane: lamps, offset and level DACs
	// LampLag hears how long a lamp word waited for its flush; WriteErr a
	// failed panel write.
	LampLag  func(time.Duration)
	WriteErr func(error)
}

// New is the board over cfg's fabric and panel plane.
// TRLC-LINKS: REQ-SDS-001
func New(cfg Config) *Board {
	b := &Board{mem: cfg.Memory}
	b.trig.reads = -1 // no trigger programmed: the one-channel mode waits for one
	b.panel.bus, b.panel.lampLag, b.panel.writeErr = cfg.Panel, cfg.LampLag, cfg.WriteErr
	b.tune.Defaults(DefaultArmSettle, cfg.Memory != nil, true)
	return b
}

var _ hal.Board = (*Board)(nil)

// SetReporting attaches what the owner hears of the panel plane: how long
// a lamp word waited for its flush, and a failed write.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) SetReporting(lampLag func(time.Duration), writeErr func(error)) {
	b.panel.lampLag, b.panel.writeErr = lampLag, writeErr
}

// SetLog attaches where the board's diagnostics go and its clock (nil:
// time.Now).
// TRLC-LINKS: REQ-SDS-001
func (b *Board) SetLog(logf func(string, ...any), now func() time.Time) {
	b.log, b.clock = logf, now
}

// SetSleep attaches how the board waits between polls (nil: time.Sleep).
// TRLC-LINKS: REQ-SDS-001
func (b *Board) SetSleep(fn func(time.Duration)) { b.sleep = fn }

// pause waits d.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) pause(d time.Duration) {
	if b.sleep != nil {
		b.sleep(d)
		return
	}
	time.Sleep(d)
}

// TRLC-LINKS: REQ-SDS-001
func (b *Board) logf(format string, args ...any) {
	if b.log != nil {
		b.log(format, args...)
	}
}

// TRLC-LINKS: REQ-SDS-001
func (b *Board) now() time.Time {
	if b.clock != nil {
		return b.clock()
	}
	return time.Now()
}

// HasMemory reports whether the SRAM fabric is there.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) HasMemory() bool { return b.mem != nil }

// Memory is the fabric's port, for the paths the HAL does not cover yet
// (decoded capture, the stacking scan, the panel chain, the drum streams).
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Memory() Memory { return b.mem }

// SetProfile attaches the scope's profile. It, SetFrontEnd, SetLevelGrid,
// SetDevices and SetHandover attach the parts the composition builds outside
// the acquisition.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) SetProfile(p hal.Profile) { b.profile = p }

// SetFrontEnd attaches the analog front end; a Previewer's settings are
// staged by FrontEnd().Set and applied at the next Arm.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) SetFrontEnd(fe hal.FrontEnd) {
	b.frontEnd = nil
	if fe != nil {
		b.frontEnd = newFrontEndFacet(fe)
	}
}

// SetLevelGrid attaches the trigger level grid of each source.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) SetLevelGrid(g func(src int) hal.Grid) { b.levelGrid = g }

// SetHandover attaches what the supervisor gave this process.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) SetHandover(h hal.Handover) { b.handover = h }

// SetDevices attaches the display, the input and the storage.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) SetDevices(d hal.Display, in hal.Input, st hal.Storage) {
	b.display, b.input, b.storage = d, in, st
}

// Profile is the unit's capabilities.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Profile() hal.Profile { return b.profile }

// Platform is bring-up, the hand-over and the owner's housekeeping.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Platform() hal.Platform { return (*platformFacet)(b) }

// Planner is the SRAM capture plan arithmetic.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Planner() hal.Planner { return (*plannerFacet)(b) }

// Acquirer arms and serves captures.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Acquirer() hal.Acquirer { return (*acquirerFacet)(b) }

// Readout reads windows of the halted record.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Readout() hal.Readout { return (*readoutFacet)(b) }

// Trigger stages the fabric's trigger.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Trigger() hal.Trigger { return (*triggerFacet)(b) }

// FrontEnd is the analog front end the composition attached, its settings
// staged until the next Arm; without one (its SPI did not open) noFrontEnd,
// so the scope captures on at the range it has.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) FrontEnd() hal.FrontEnd {
	if b.frontEnd == nil {
		return noFrontEnd{}
	}
	return b.frontEnd
}

// Display is the display the composition attached.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Display() hal.Display { return b.display }

// Input is the panel input the composition attached.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Input() hal.Input { return b.input }

// Storage is the storage the composition attached.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Storage() hal.Storage { return b.storage }

// Streamer is the fabric's stream port, when the image has one.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Streamer() (hal.Streamer, bool) {
	if b.mem == nil {
		return nil, false
	}
	return (*streamerFacet)(b), true
}

// Images is the FPGA image set, when the composition attached a loader.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Images() (hal.Images, bool) {
	if b.images == nil {
		return nil, false
	}
	return (*imagesFacet)(b), true
}

// Stacker is the stacking image's accumulator, when it is fitted.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Stacker() (hal.Stacker, bool) {
	if b.mem == nil || b.images == nil || !b.images.HasStack() {
		return nil, false
	}
	return (*stackerFacet)(b), true
}

// Segments reports no segmented memory: the SDS1000CML+ has none, nor a
// counter, a logic probe or a generator.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Segments() (hal.Segments, bool) { return nil, false }

// Counter reports no hardware frequency counter.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Counter() (hal.Counter, bool) { return nil, false }

// LogicProbe reports no logic probe.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) LogicProbe() (hal.LogicProbe, bool) { return nil, false }

// Generator reports no waveform generator.
// TRLC-LINKS: REQ-SDS-001
func (b *Board) Generator() (hal.Generator, bool) { return nil, false }

// Extensions are the scope-only routes the composition attached: the web
// adapter's (SetExtensions), served by the core's web server.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-161
func (b *Board) Extensions() []hal.Extension { return b.extensions }

// SetExtensions attaches the scope-only routes: the decoded capture and the
// stacking session hand their bus work to the owner, the panel scan reads
// through the fabric's lock (ReadMatrix's).
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-161
func (b *Board) SetExtensions(x []hal.Extension) { b.extensions = x }

// TRLC-LINKS: REQ-SDS-001
func (b *Board) count(f func(*boardDiag)) {
	b.diagMu.Lock()
	f(&b.diag)
	b.diagMu.Unlock()
}

// TRLC-LINKS: REQ-SDS-001
func (b *Board) diagJSON() json.RawMessage {
	b.diagMu.Lock()
	d := b.diag
	b.diagMu.Unlock()
	d.Image = imageName(b.imageNow().name)
	h := b.ConverterHealth()
	d.ADCFault, d.ADCRecoveries, d.ADCRecovery, d.ADCCheckMs = h.Fault, h.Recoveries, h.Recovery, h.CheckMs
	b.scan.mu.Lock()
	d.PanelRejects = b.scan.rejects
	b.scan.mu.Unlock()
	out, _ := json.Marshal(d)
	return out
}

// recordID is the record's identity as the frames carry it.
// TRLC-LINKS: REQ-SDS-001
func recordID(m sramcapture.Metadata) sample.RecordID {
	return sample.RecordID{Epoch: m.EventEpoch, Seq: m.RecordID}
}
