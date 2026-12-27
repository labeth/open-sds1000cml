// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"math"
	"slices"
	"time"

	"github.com/labeth/open-dso-core/decodedlines"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/streamview"
	"github.com/labeth/open-dso-core/uimodel/panel"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	"github.com/labeth/open-sds1000cml/app/internal/buildinfo"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// TRLC-LINKS: REQ-SDS-164
type statusReply struct {
	engine.Stats
	ScaleGen      uint64        `json:"scale_gen,omitempty"` // the settings a reading is of (the frame's scale_gen)
	Tdivs         []float64     `json:"tdivs"`
	FullRateTdivS float64       `json:"full_rate_tdiv_s"`     // the slowest timebase sampled at the full rate (BUS detection's retry)
	FullRateS     float64       `json:"full_rate_s"`          // that rate's sample interval: a record at it needs no full-rate look again
	TrigVolts     *float64      `json:"trig_volts,omitempty"` // none while no level was ever set
	TrigZero      float64       `json:"trig_zero"`            // active source-detent trig cal: code = zero − cpv·V (BNC volts)
	TrigCpv       float64       `json:"trig_cpv"`             // DAC codes per input-volt at the source detent
	TrigCodeMin   uint16        `json:"trig_code_min"`
	TrigCodeMax   uint16        `json:"trig_code_max"`
	Stream        *streamStatus `json:"stream,omitempty"`     // the BUS sheet's Stream mode
	Waiting       bool          `json:"waiting"`              // a trigger the FPGA decides armed, running, nothing published lately: WAIT, not the held frame's T'D
	WaitS         float64       `json:"wait_s,omitempty"`     // seconds it has waited
	SoundHeld     string        `json:"sound_held,omitempty"` // a page holds the audio stream: the LCD's notice
	SlowReads     bool          `json:"slow_reads,omitempty"` // the records are read word by word: DMA did not start
	Vdivs         []float64     `json:"vdivs,omitempty"`
	Vdiv1         float64       `json:"vdiv1,omitempty"`
	Vdiv2         float64       `json:"vdiv2,omitempty"`
	Probe1        float64       `json:"probe1,omitempty"`
	Probe2        float64       `json:"probe2,omitempty"`
	On1           *bool         `json:"on1,omitempty"` // the channel is on; none on a front end that does not switch
	On2           *bool         `json:"on2,omitempty"`
	Cpl1          int           `json:"cpl1"` // 0=DC 1=AC 2=GND
	Cpl2          int           `json:"cpl2"`
	Bwl1          *int          `json:"bwl1,omitempty"` // 1: the 20 MHz limit is on; none on a front end without it
	Bwl2          *int          `json:"bwl2,omitempty"`
	Inv1          bool          `json:"inv1"` // display-level trace invert (SCPI Cn:INVS shadow — the truth)
	// TrigRepeat is the scope's COMPARE caption on the trigger source: whether
	// it repeats capture after capture, which a master or a mask needs; warn
	// when it does not.
	TrigRepeat     string        `json:"trig_repeat,omitempty"`
	TrigRepeatWarn bool          `json:"trig_repeat_warn,omitempty"`
	Inv2           bool          `json:"inv2"`
	Zoom1          int           `json:"zoom1,omitempty"`
	Zoom2          int           `json:"zoom2,omitempty"`
	VdivLive       bool          `json:"vdiv_live"` // false until the first emit
	Off1V          float64       `json:"off1_v"`
	Off2V          float64       `json:"off2_v"`
	CalSource      string        `json:"cal_source,omitempty"`
	DC1V           float64       `json:"dc1_v"` // calibrated DC diagnostic (GAIN/110)
	DC2V           float64       `json:"dc2_v"`
	Version        string        `json:"version"`
	Panel          *panel.Status `json:"panel,omitempty"` // what the LCD, its F-keys and the lamps show (read-only)

	// Device super-res (panel stack-and-crunch) live state; omitted when inactive.
	SRActive   bool    `json:"sr_active,omitempty"`
	SRReview   bool    `json:"sr_review,omitempty"`
	SRBits     float64 `json:"sr_bits,omitempty"`
	SRFrames   int     `json:"sr_frames,omitempty"`
	SRRejected int     `json:"sr_rejected,omitempty"`
	SRStatus   string  `json:"sr_status,omitempty"`

	// Realtime acquisition checker (instrumentation only): HALF-record diagnosis.
	HalfRate float64            `json:"half_rate"` // fraction HALF over the last ≤64 samples
	AcqLog   []engine.AcqSample `json:"acq_log"`   // last ≤24 frames, most-recent-last
	CmdLog   []engine.CmdNote   `json:"cmd_log"`   // last ≤16 web set-control calls
}

// status is the /api/status document: everything the page polls once a
// second — the engine's stats (with the levels' DAC codes: codesIn), the
// timebase ladder, the trigger level's calibration, each channel's front
// end, the panel snapshot, the decoded stream and super-res state, and the
// acquisition checker's logs.
// TRLC-LINKS: REQ-SDS-164
func (s *Scope) status() any {
	st := s.codesIn(s.sc.Snapshot())
	rep := statusReply{
		Stats:         st,
		ScaleGen:      st.ScaleGen,
		Tdivs:         ladder.tdivs,
		FullRateTdivS: ladder.fullRateTdiv,
		FullRateS:     ladder.fullRateS,
		TrigCodeMin:   engine.TrigCodeMin,
		TrigCodeMax:   engine.TrigCodeMax,
		Version:       buildinfo.String(),
	}
	// NORMAL, and in AUTO a serial match, zones or a qualifier: the FPGA
	// fires on those only (the LCD names the trigger it waits for). A board
	// whose triggers are nearly all dropped waits for a good one, also just
	// after one.
	decided := st.Norm || st.SerialMode != 0 || st.ZoneMode != 0 || st.TrigType != 0
	if sp, ok := s.sc.(interface{ SincePublish() time.Duration }); ok && decided && st.Running {
		since := sp.SincePublish()
		if rep.Waiting = st.Norm && st.TrigRejected || since > time.Duration(math.Max(1, 25*st.TdivS)*float64(time.Second)); rep.Waiting {
			rep.WaitS = math.Round(since.Seconds())
		}
	}
	if sr, ok := s.sc.(interface{ SlowReads() bool }); ok {
		rep.SlowReads = sr.SlowReads()
	}
	if sr, ok := s.panel.(superresReporter); ok {
		rep.SRActive, rep.SRReview, rep.SRBits, rep.SRFrames, rep.SRRejected, rep.SRStatus = sr.SuperresStatus()
	}
	if sr, ok := s.panel.(interface {
		StreamStatus() (streamview.View, bool)
	}); ok {
		if v, on := sr.StreamStatus(); on {
			rep.Stream = &streamStatus{
				State: v.State.String(), Label: v.Label, Units: v.Units, Errors: v.Errors, Checked: v.Checked, CheckedAs: v.CheckedAs,
				Lost: v.Lost, Lines: v.Lines, UnitsPerSecond: v.UnitsPerSecond, Err: v.Err, Note: v.Note, Record: v.RecordAvailable,
				TriggerLine: v.TriggerLine, Mode: v.Mode,
				FifoHigh: v.Health.FifoHigh, GapMs: float64(v.Health.Gap.Microseconds()) / 1000, Bursts: v.Health.Bursts,
			}
			for _, l := range v.Health.Last[:min(v.Health.Bursts, decodedlines.LossBursts)] {
				rep.Stream.LastBursts = append(rep.Stream.LastBursts, lossBurst{l.At.Seconds(), l.Lost})
			}
		}
	}
	if reporter, ok := s.panel.(interface{ PanelStatus() panel.Status }); ok {
		view := reporter.PanelStatus()
		rep.Panel = &view
	}
	if sh, ok := s.panel.(interface{ SoundHeld() string }); ok {
		rep.SoundHeld = sh.SoundHeld()
	}
	if rc, ok := s.panel.(interface{ RepeatCaption() (string, bool) }); ok {
		rep.TrigRepeat, rep.TrigRepeatWarn = rc.RepeatCaption()
	}
	inverted, volts := false, engine.TrigLevelVolts(st.TrigCode)
	if s.invSrc != nil {
		inv := s.invSrc()
		rep.Inv1, rep.Inv2 = inv[0], inv[1]
		inverted = inv[st.TrigSource&1]
	}
	rep.AcqLog, rep.HalfRate = s.sc.AcqLog(24)
	rep.CmdLog = s.sc.CmdLog(16)
	if s.fe != nil {
		rep.Vdivs = analog.VdivsV()
		// with the generation of those very V/div: the page shows no reading
		// of an older one beside them
		s.whole(func() {
			rep.Vdiv1, rep.Vdiv2 = s.fe.VdivV(0), s.fe.VdivV(1)
			rep.ScaleGen = s.sc.Snapshot().ScaleGen
		})
		rep.Zoom1, rep.Zoom2 = s.fe.Zoom(0), s.fe.Zoom(1)
		rep.VdivLive = s.fe.Emitted()
		rep.Probe1 = s.fe.ProbeFactor(0)
		rep.Probe2 = s.fe.ProbeFactor(1)
		rep.Cpl1 = s.fe.Coupling(0)
		rep.Cpl2 = s.fe.Coupling(1)
		if bw, can := s.fe.(interface{ BWL(ch int) bool }); can {
			var on [2]int
			for ch := range on {
				if bw.BWL(ch) {
					on[ch] = 1
				}
			}
			rep.Bwl1, rep.Bwl2 = &on[0], &on[1]
		}
		// The trigger level is input-referred to its source channel through
		// that channel's per-detent cal (slope + zero) AND its probe. Also
		// publish the active {zero, cpv} so the browser converts drag→code with
		// the same slope the server uses (measured global fit, 911 codes/V).
		volts = s.fe.TrigVolts(st.TrigCode, st.TrigSource)
		rep.TrigZero, rep.TrigCpv = s.fe.TrigCalActive(st.TrigSource)
	}
	if inverted { // the level the inverted trace shows
		volts = 0 - volts
	}
	if st.TrigCode != 0 {
		rep.TrigVolts = &volts
	}
	if sw, ok := s.fe.(channelSwitch); ok {
		on1, on2 := sw.ChannelOn(0), sw.ChannelOn(1)
		rep.On1, rep.On2 = &on1, &on2
	}
	if s.fe != nil {
		rep.CalSource = s.fe.CalSource()
		// Calibrated DC diagnostic over the latest frame's record means. The
		// GAIN/110 mapping is for the deep 50-codes/div scale; roll codes are
		// half-scale, so skip the diagnostic on a roll frame rather than
		// report double the true voltage.
		s.sc.WithFrame(func(f *sample.Frame) {
			if f == nil || f.Len() == 0 || f.Flags.Has(sample.Envelope) || f.Content == sample.PeakPairs || engine.HalfScale(f) {
				return
			}
			dc := func(ch int, v *float64) { // a channel off keeps no reading
				t := acq.TraceOf(f, ch)
				if t == nil || len(t.Codes8) < f.Len() {
					return
				}
				sum := 0
				for _, c := range t.Codes8[:f.Len()] {
					sum += int(c)
				}
				*v = s.fe.DCVolts(ch, float64(sum)/float64(f.Len())) * s.fe.ProbeFactor(ch)
				if ch == 0 && rep.Inv1 || ch == 1 && rep.Inv2 {
					*v = 0 - *v
				}
			}
			dc(0, &rep.DC1V)
			dc(1, &rep.DC2V)
		})
	}
	rep.Off1V, rep.Off2V = s.lv.OffsetIn(0, st), s.lv.OffsetIn(1, st)
	if s.fe != nil { // report offsets at the probe tip, matching the frame's off_v
		rep.Off1V *= s.fe.ProbeFactor(0)
		rep.Off2V *= s.fe.ProbeFactor(1)
	}
	return rep
}

// codesIn is st with the comparator's and the offsets' DAC codes the
// levels keep (over the instrument model alone the controls' snapshot
// carries none); st as it is over the engine, whose snapshot carries them.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-098
func (s *Scope) codesIn(st engine.Stats) engine.Stats {
	if cl, ok := s.lv.(codeLevels); ok {
		return cl.CodesIn(st)
	}
	return st
}

// lossBurst is events the stream lost close together: how many, and when from
// the stream's first event on.
type lossBurst struct {
	AtS  float64 `json:"at_s"`
	Lost uint64  `json:"lost"`
}

// streamStatus is the decoded stream in /api/status (ADR-PANEL-DECODED-STREAM).
type streamStatus struct {
	State     string `json:"state"`
	Label     string `json:"label"`
	Units     uint64 `json:"units"`
	Errors    uint64 `json:"errors"`
	Checked   uint64 `json:"checked"`    // what the errors were found among
	CheckedAs string `json:"checked_as"` // frames, words or units
	Lost      uint64 `json:"lost"`
	// FifoHigh is the most events a look found in the FPGA's queue, GapMs the
	// longest time between two looks, Bursts the losses and LastBursts the
	// newest of them.
	FifoHigh       uint32      `json:"fifo_high"`
	GapMs          float64     `json:"gap_ms"`
	Bursts         uint32      `json:"bursts"`
	LastBursts     []lossBurst `json:"last_bursts,omitempty"`
	Lines          int         `json:"lines"`
	UnitsPerSecond float64     `json:"units_per_s"`
	Err            string      `json:"err,omitempty"`
	Note           string      `json:"note,omitempty"` // while starting: why it takes seconds
	Record         bool        `json:"record"`
	TriggerLine    int         `json:"trigger_line"`
	Mode           string      `json:"mode,omitempty"` // gap-free (FPGA or software decode) or captures with the share read
}

// ladder is the timebase ladder and what follows from it, worked out once:
// the status poll asked the engine for three copies of it every time.
var ladder = func() (l struct {
	tdivs                   []float64
	fullRateTdiv, fullRateS float64
},
) {
	l.tdivs = engine.SupportedTdivs()
	l.fullRateTdiv = engine.FullRateTdiv(l.tdivs)
	l.fullRateS = engine.PlanSRAM(slices.Min(l.tdivs)).SampleS
	return l
}()
