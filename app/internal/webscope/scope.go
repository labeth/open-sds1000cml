// Package webscope is the SDS1000CML+ as the shared web server sees it: the
// core's web scope (scopeweb) over this scope's engine, frame fan-out,
// vertical front end and panel controller, with the hooks for the state the
// engine keeps outside the core's instrument model, and the scope's own
// routes. It is a pure producer/consumer against the engine: it only calls
// staging setters and reads frame copies and stat snapshots — never the bus
// (spec 09 §1).
// ENGMODEL-OWNER-UNIT: FU-APP-WEB
package webscope

import (
	"context"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/scopeweb"
	"github.com/labeth/open-dso-core/uimodel/panel"
	"github.com/labeth/open-dso-core/webserver"
	"github.com/labeth/open-dso-core/webserver/wire"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000cml/app/internal/buildinfo"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// Engine is the engine surface the web server needs (the setters come from
// the HAL scope; WithFrame comes from the frames.Fanout — the cycle's
// single-consumer read slot belongs to the fan-out, and every other reader
// works on its snapshot under the fan-out lock).
// TRLC-LINKS: REQ-SDS-161, REQ-SDS-162, REQ-SDS-163, REQ-SDS-164
type Engine interface {
	instrument.Controls
	WithFrame(fn func(*sample.Frame))
	QuietRLock()   // block during the engine's load-sensitive windows (settle+drain)
	QuietRUnlock() // release
	SetFramePeriod(ms int) int
	SetStreamMode(on bool) bool
	SetZones(z []engine.Zone)
	Zones() []engine.Zone
	SetZoneMode(m int)
	SetMask(m *engine.Mask)
	SetMaskMode(m int)
	ClearMaskFails()
	MaskFails() []engine.MaskFail
	SetSerialParams(p engine.SerialParams)
	SetSerialMode(m int)
	SetBodeMode(on bool, refCh, dutCh int)
	ClearBode()
	BodePoints() []engine.BodePoint

	// Realtime acquisition checker (instrumentation only).
	AcqLog(n int) ([]engine.AcqSample, float64)
	CmdLog(n int) []engine.CmdNote
	NoteCmd(name string, val float64)
}

// tuner is the live tuning (debug /api/debug/tune) of the frame-rate and
// CPU knobs: the board's (acq.Board), else the engine's.
type tuner interface {
	Tune(engine.TuneVals) engine.TuneVals
	TuneSnapshot() engine.TuneVals
}

// codeLevels is levels that keep the DAC codes beside the controls'
// snapshot (board.Levels.CodesIn): over the instrument model alone the
// snapshot carries none.
type codeLevels interface {
	CodesIn(st engine.Stats) engine.Stats
}

// Analog is the vertical front-end surface (implemented by
// *analog.FrontEnd). It is producer-direct — off the GPMC bus — so the web
// layer drives it without going through the engine (spec 09 §1). May be nil
// when the SPI nodes are unavailable.
// TRLC-LINKS: REQ-SDS-161, REQ-SDS-162, REQ-SDS-163, REQ-SDS-164
type Analog interface {
	SetVdivV(ch int, v float64) error
	VdivV(ch int) float64  // at the BNC
	RangeV(ch int) float64 // the analog range's V/div the codes are on, gain trim included
	Zoom(ch int) int
	Emitted() bool
	CalSource() string
	DCVolts(ch int, meanCode float64) float64
	SetProbe(ch int, x float64)
	ProbeFactor(ch int) float64
	SetCoupling(ch, mode int) error
	Coupling(ch int) int
	// The page's trigger level is the comparator DAC code: the status
	// document gives its volts and the calibration the page converts a drag
	// with (triglevelcode, trig_zero, trig_cpv).
	TrigVolts(code uint16, srcCh int) float64
	TrigCalActive(srcCh int) (zero, cpv float64)
}

// channelSwitch is a front end whose channels switch on and off: the page's
// CH switches set them, and follow the scope's keys (on1, on2 of the status).
// TRLC-LINKS: REQ-SDS-162, REQ-SDS-293
type channelSwitch interface {
	ChannelOn(ch int) bool
	SetChannelOn(ch int, on bool)
}

// userCalSource is a front end that exposes the user calibration in force
// (*analog.FrontEnd): capsOfThisScope reads its measured channel responses on
// every capabilities build so /api/caps reflects changes without a restart.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
type userCalSource interface {
	UserCal() *analog.UserCal
}

// Levels is the board's trigger level and offsets: offsets in volts at the
// BNC, and the page's trigger control as the DAC code it sends.
// TRLC-LINKS: REQ-SDS-161, REQ-SDS-162
type Levels interface {
	SetTrigLevelCode(code uint16) uint16
	SetOffset(ch int, v float64) float64
	OffsetIn(ch int, st engine.Stats) float64
}

// Panel is the front-panel injection surface (spec 08 §6): drive any button or
// knob over the API so only the physical matrix decode needs a real press.
// TRLC-LINKS: REQ-SDS-162
type Panel interface {
	InjectButton(name string) bool
	InjectKnob(name string, dir, steps int) bool
}

// superresReporter is the optional device super-res status surface (the panel
// Controller implements it). Handlers type-assert so test doubles can omit it.
// TRLC-LINKS: REQ-SDS-164
type superresReporter interface {
	SuperresStatus() (active, review bool, bits float64, frames, rejected int, status string)
}

// frameWaiter is the optional long-poll surface: implemented by main's
// scopeSource (delegating to the fan-out's WaitNext). Test doubles without
// it degrade to a short seq poll.
// TRLC-LINKS: REQ-SDS-163
type frameWaiter interface {
	WaitNextFrame(last uint64, timeout time.Duration) uint64
}

// busSampler is the engine's lease of bus samples: while it holds, the
// frames are records sampled at the interval leased.
type busSampler interface {
	LeaseBusSamples(float64, time.Duration)
}

// Scope is the SDS1000CML+ as webserver.Scope: the core's web scope
// (scopeweb) over this scope's engine, with the hooks for what the engine
// still keeps outside the core's instrument model. The status document is
// the engine's own counters (engine.Stats) and the front end's state; the
// controls are the engine's setters, the front end's and the board's
// levels (run control in the engine's flags, the trigger level as the DAC
// code the page sends); the scales are the front end's analog range at
// 25 codes a division with the offset read back from its DAC code. Each
// goes to the core when the instrument model takes that state.
// TRLC-LINKS: REQ-SDS-161, REQ-SDS-162, REQ-SDS-163, REQ-SDS-164
type Scope struct {
	*scopeweb.Scope
	sc     Engine
	fe     Analog
	lv     Levels
	panel  Panel
	screen func() []byte // PNG of the current LCD render (device-screen view)

	// invSrc reports the per-channel display-invert state (SCPI Cn:INVS).
	// The SCPI handler's shadow is the single source of truth; main wires
	// this to scpi.Handler.Inverted via SetInvertSource before serving.
	// Nil (tests, no SCPI) means no inversion.
	invSrc func() [2]bool

	// setups is the numbered setup store behind /api/setup (SetSetupMemory).
	setups webserver.Setups

	sound  scopeweb.SoundStream // the audio stream SOUND reports; nil: none
	capsOn bool                 // WithBoard: the capabilities document can be served
}

// Option completes the scope's configuration.
type Option func(*options)

// options are the core web scope's configuration and this scope's own
// sources.
type options struct {
	scopeweb.Config
	stack  fpgaStackSource   // the stacking session's source; nil: the engine's
	routes []webserver.Route // the application's own routes beside the scope's
}

// WithRoutes adds the application's own routes (the user calibration's)
// to the scope's.
// TRLC-LINKS: REQ-SDS-161, REQ-SDS-294
func WithRoutes(r ...webserver.Route) Option {
	return func(o *options) { o.routes = append(o.routes, r...) }
}

// WithBoard makes the board's HAL the source of the capabilities document
// (WithCaps): its profile, front end and trigger, completed with what this
// engine serves beyond them.
// TRLC-LINKS: REQ-SDS-164
func WithBoard(b hal.Board) Option { return func(o *options) { o.Board = b } }

// WithParts takes from p the parts that run beside the engine the scope is
// given, on the owner of the core's cycle (scopeapp.WebParts): the audio
// stream and its takes, and the client decode. The engine's own, where it has
// them, stay.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-274
func WithParts(p scopeweb.Parts) Option {
	return func(o *options) {
		if o.Parts.Sound == nil {
			o.Parts.Sound, o.Parts.SoundTakes = p.Sound, p.SoundTakes
		}
		if o.Parts.ClientDecode == nil {
			o.Parts.ClientDecode = p.ClientDecode
		}
	}
}

// WithStacker makes src the FPGA stacking session's source (the stacking
// route): the board's session as LONG work on the owner of the core's
// cycle (the HAL scope's engine, panel.BoardStacker); without it the
// engine's.
// TRLC-LINKS: REQ-SDS-141
func WithStacker(src FPGAStacker) Option { return func(o *options) { o.stack = src } }

// FPGAStacker is an FPGA stacking session's source.
type FPGAStacker interface {
	FPGAStack(context.Context, engine.FPGAStackRequest) (engine.FPGAStackResult, error)
}

// userCal is the front end's active user calibration (nil without one).
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
func (s *Scope) userCal() *analog.UserCal {
	if src, ok := s.fe.(userCalSource); ok {
		return src.UserCal()
	}
	return nil
}

// chainFromUserCal projects the active user calibration's measured channel
// magnitude responses (in channel order) onto the capabilities' vertical chain
// tables and returns the lowest positive -3 dB frequency among them (0 if
// none).
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
func chainFromUserCal(u *analog.UserCal) ([]wire.ChainResponse, float64) {
	if u == nil {
		return nil, 0
	}
	var chain []wire.ChainResponse
	var minF3 float64
	for _, ch := range []int{1, 2} {
		r, ok := u.ResponseFor(ch)
		if !ok || len(r.H) < 2 || !(r.DfHz > 0) {
			continue
		}
		chain = append(chain, wire.ChainResponse{
			Ch:    r.Ch,
			Probe: r.Probe,
			DfHz:  r.DfHz,
			H:     r.H,
			F3Hz:  r.F3Hz,
		})
		if r.F3Hz > 0 && (minF3 == 0 || r.F3Hz < minF3) {
			minF3 = r.F3Hz
		}
	}
	return chain, minF3
}

// capsOfThisScope completes the HAL's projection with what this engine
// serves: the four trigger types it programs, 25 codes a division, its five
// acquisition modes, its record depths, the 20 MHz limit, the 1 MΩ input,
// the measured channel magnitude responses from the user calibration in force,
// the five F-keys (the page's own assumptions of a scope without caps, so its
// page is the same with them), and the setup memory this adapter holds.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
func (s *Scope) capsOfThisScope(c *wire.Caps) {
	if s.setups != nil {
		c.Features["setups"] = wire.Feature{OK: true, Slots: panel.SetupSlots}
	}
	c.Vertical.BWLimits = []string{"full", "20M"}
	c.Vertical.Chain, c.Vertical.ChainF3Hz = chainFromUserCal(s.userCal())
	c.Trigger.Types = []string{"edge", "pulse", "slope", "video"}
	c.Codes.CodesPerDiv = 25
	c.Acquisition.Modes = []string{"normal", "average", "eres", "peak", "precision"}
	c.Timebase.Depths = []int{2048, 6144, 14336, 20480}
	c.Vertical.Impedances = []string{"1M"}
	c.UI.FKeys = 5
}

// WithCaps is the scope serving its capabilities document when it was
// made WithBoard; else the scope as it is.
// TRLC-LINKS: REQ-SDS-164
func (s *Scope) WithCaps() webserver.Scope {
	if !s.capsOn {
		return s
	}
	return capsScope{s}
}

// capsScope is the scope with its capabilities (webserver.CapsSource).
type capsScope struct{ *Scope }

// Caps is the capabilities document.
// TRLC-LINKS: REQ-SDS-164
func (c capsScope) Caps() wire.Caps { return c.CapsDocument() }

// CapsGen is the document's generation.
// TRLC-LINKS: REQ-SDS-164
func (c capsScope) CapsGen() uint64 { return c.CapsDocument().Gen }

// extensionHolder is a board that carries the scope's own routes as its
// extensions.
type extensionHolder interface {
	SetExtensions([]hal.Extension)
}

// New is the SDS1000CML+ scope over the engine sc and the board's levels lv;
// fe and panel may be nil, and screen renders the LCD as a PNG.
// TRLC-LINKS: REQ-SDS-161, REQ-SDS-162, REQ-SDS-163, REQ-SDS-164
func New(sc Engine, fe Analog, lv Levels, panel Panel, screen func() []byte, opts ...Option) *Scope {
	s := &Scope{sc: sc, fe: fe, lv: lv, panel: panel, screen: screen}
	o := options{Config: scopeweb.Config{
		Frames:   s.frames(),
		Version:  buildinfo.String(),
		Product:  "open-sds1000cml",
		Screen:   screen,
		Parts:    s.parts(),
		Status:   s.status,
		Controls: controlSetter{s},
		Scales:   scales{s},
		Quiet:    sc,
	}}
	if panel != nil {
		o.UI = panel
	}
	for _, opt := range opts {
		opt(&o)
	}
	cfg := &o.Config
	s.sound = cfg.Parts.Sound
	// The scope's own routes are its board's extensions where the board
	// holds them (scopeweb serves Board.Extensions); without a board they
	// are the scope's routes. The panel scan is the board's, else the
	// engine's.
	ps, _ := sc.(panelScanner)
	if b, ok := cfg.Board.(panelScanner); ok {
		ps = b
	}
	ext := append(s.extensions(ps, cfg.Board, o.stack), extensionsOf(o.routes)...)
	if h, ok := cfg.Board.(extensionHolder); ok {
		h.SetExtensions(ext)
	} else {
		cfg.Routes = routesOf(ext)
	}
	if cfg.Board != nil {
		s.capsOn = true
		cfg.CapsEdit = s.capsOfThisScope
	}
	s.Scope = scopeweb.New(*cfg)
	return s
}

// parts are the core engine's parts this engine runs, as far as it (or a
// test double) has them.
// TRLC-LINKS: REQ-SDS-162, REQ-SDS-265, REQ-SDS-018
func (s *Scope) parts() scopeweb.Parts {
	p := scopeweb.Parts{
		Zones:  s.sc,
		Serial: serialTrigger{s},
		Masks:  maskTest{s},
		Bode:   s.sc,
		Leases: leases{s},
	}
	if src, ok := s.sc.(scopeweb.SoundStream); ok {
		p.Sound = src
	}
	if tk, ok := s.sc.(scopeweb.SoundTaker); ok {
		p.SoundTakes = tk
	}
	if a, ok := s.panel.(scopeweb.SoundArbiter); ok {
		p.SoundLease = a
	}
	if sp, ok := s.panel.(soundPanel); ok {
		p.SoundControl = soundControls{s: s, sp: sp}
	}
	if cd, ok := s.sc.(scopeweb.ClientDecoder); ok {
		p.ClientDecode = cd
	}
	if bs, ok := s.sc.(busSampler); ok {
		p.RecordLease = bs.LeaseBusSamples
	}
	return p
}

// SetInvertSource wires the SCPI INVS shadow — the single source of truth for
// display-level trace inversion — into the /api/status snapshot (inv1/inv2),
// which the page applies in its trace draw path. Call before serving.
// TRLC-LINKS: REQ-SDS-164
func (s *Scope) SetInvertSource(fn func() [2]bool) { s.invSrc = fn }

// SetSetupMemory wires the setup store behind /api/setup: settings.Slots,
// the same store as the front panel's SAVE/RECALL key and SCPI *SAV/*RCL, so
// a setup saved in the browser recalls on the scope. Call before serving;
// without it the endpoint answers that setup memory is unavailable.
// TRLC-LINKS: REQ-SDS-219
func (s *Scope) SetSetupMemory(m webserver.Setups) { s.setups = m }

// Setups is the setup store wired with SetSetupMemory.
// TRLC-LINKS: REQ-SDS-219
func (s *Scope) Setups() (webserver.Setups, bool) { return s.setups, s.setups != nil }

// frames is the engine's fan-out, with its lent records (scopeweb.FrameHolder)
// where the engine lends them.
// TRLC-LINKS: REQ-SDS-163
func (s *Scope) frames() scopeweb.FrameSource {
	if h, ok := s.sc.(scopeweb.FrameHolder); ok {
		return lendingSource{frameSource{s}, h}
	}
	return frameSource{s}
}

// lendingSource is a frameSource whose engine lends its records.
type lendingSource struct {
	frameSource
	scopeweb.FrameHolder
}

// frameSource is the engine's fan-out as the web scope reads it.
type frameSource struct{ s *Scope }

// TRLC-LINKS: REQ-SDS-163
func (f frameSource) WithFrame(fn func(*sample.Frame)) { f.s.sc.WithFrame(fn) }

// WaitNext parks until a frame after since has published, or timeout.
// TRLC-LINKS: REQ-SDS-163
func (f frameSource) WaitNext(since uint64, timeout time.Duration) uint64 {
	if fw, ok := f.s.sc.(frameWaiter); ok {
		return fw.WaitNextFrame(since, timeout)
	}
	// test doubles: degrade to a short seq poll
	var seq uint64
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		f.s.sc.WithFrame(func(fr *sample.Frame) {
			if fr != nil {
				seq = fr.Seq
			}
		})
		if seq != since {
			return seq
		}
		time.Sleep(20 * time.Millisecond)
	}
	return seq
}
