// ENGMODEL-OWNER-UNIT: FU-APP-ANALOG

// Package board is the SDS1000CML+'s side of the controllers' boundary for
// the levels its DACs hold: the trigger comparator's level and the channels'
// offsets. The controllers (panel, SCPI, web, settings) speak volts; the DAC
// codes, their ranges and the calibration that converts them stay here, in
// the analog front end and in the engine's hardware files.
package board

import (
	"math"
	"sync/atomic"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-sds1000-board/analog"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// Engine is what the levels need of the engine: the DAC codes it stages at
// the frame boundary, and its state.
type Engine interface {
	Snapshot() engine.Stats
	SetTrigLevelCode(code uint16) uint16
	SetOffsetDAC(ch int, code uint16)
}

// FrontEnd is the analog front end's calibration of the trigger comparator
// and the offset DACs (*analog.FrontEnd).
type FrontEnd interface {
	TrigCode(volts float64, srcCh int) float64
	TrigVolts(code uint16, srcCh int) float64
	SetOffset(ch int, volts float64) uint16
	OffsetVolts(ch int, code uint16) float64
}

// Levels converts volts to the DAC codes the engine stages and back. Without
// a front end (no SPI) the trigger level follows the measured global fit and
// the offsets the boot detent's law.
type Levels struct {
	eng Engine
	fe  FrontEnd          // nil: the global fits
	m   *instrument.Model // nil: no instrument model to hold the level

	upsideDown atomic.Uint32 // bit ch: channel ch is drawn upside down (SetInverted)
}

// SetInverted tells the levels that channel ch is drawn upside down: its
// trigger level is then in the volts shown, over a comparator that stays on the
// input's. byHand is the user's own invert, which the trigger goes along with
// (instrument.Model.SetMirrored).
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) SetInverted(ch int, on, byHand bool) {
	if ch < 0 || ch > 1 {
		return
	}
	if bit := uint32(1) << ch; on {
		l.upsideDown.Or(bit)
	} else {
		l.upsideDown.And(^bit)
	}
	if l.m != nil {
		l.m.SetMirrored(ch, on, byHand)
		l.Reproject() // the code stays, its volts change sign
	}
}

// shown is volts v at channel ch's tip as the screen shows them, and back.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) shown(v float64, ch int) float64 {
	if ch >= 0 && ch < 2 && l.upsideDown.Load()>>ch&1 != 0 {
		return 0 - v // no negative zero
	}
	return v
}

// New returns the levels over eng and fe; fe may be nil.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-095
func New(eng Engine, fe FrontEnd) *Levels { return &Levels{eng: eng, fe: fe} }

// The measured global trigger fit used without a front end: code =
// trigZeroFit - trigCPVFit·V at the BNC.
const (
	trigZeroFit = 31437.0
	trigCPVFit  = 911.0
)

// Project makes the instrument model hold the trigger level in volts at
// its source's tip, as the comparator's code gives it: at every level
// written here and at every Reproject; over the model alone (ModelCodes)
// also at every change of the model's trigger source.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) Project(m *instrument.Model) {
	l.m = m
	if _, alone := l.eng.(*ModelCodes); alone {
		m.OnTrigSource(l.Reproject) // over the engine its controls re-project (cmlControls)
	}
	l.Reproject()
}

// Reproject puts the comparator's level into the instrument model again:
// the code stays where it is when the source, its V/div or its probe
// changes, and its volts move with them. A comparator never set (the boot
// level) leaves the model's level unset, and a trigger measured at shares of
// the swing keeps them.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) Reproject() {
	if inVolts, _ := l.running(); inVolts {
		l.put()
	}
}

// running reports whether the model's trigger runs at its level in volts,
// and whether it is a pulse trigger at its share of the swing instead.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) running() (inVolts, share bool) {
	if l.m == nil {
		return true, false
	}
	l.m.View(func(s *instrument.State) { inVolts, share = s.Trigger.LevelInVolts(), s.Trigger.LevelIsShare() })
	return inVolts, share
}

// put puts the comparator's level, just set, into the instrument model: a
// pulse trigger at its share of the swing runs at the level from now on. A
// slope or video trigger measures at shares of its own: the level waits for
// the next type (ShareTrigger).
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) put() {
	if l.m == nil {
		return
	}
	if inVolts, share := l.running(); !inVolts && !share {
		return
	}
	st := l.eng.Snapshot()
	if st.TrigCode == 0 {
		return
	}
	l.m.SetTrigLevel(l.trigVoltsOf(st.TrigCode, st.TrigSource))
}

// trigCodeOf is the DAC code for the trigger level at v volts at source
// src's probe tip as the screen shows it, unrounded.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) trigCodeOf(v float64, src int) float64 {
	v = l.shown(v, src)
	if l.fe != nil {
		return l.fe.TrigCode(v, src)
	}
	return trigZeroFit - trigCPVFit*v
}

// trigVoltsOf is the level DAC code c holds, in volts at source src's tip as
// the screen shows it.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) trigVoltsOf(c uint16, src int) float64 {
	if l.fe != nil {
		return l.shown(l.fe.TrigVolts(c, src), src)
	}
	return l.shown(engine.TrigLevelVolts(c), src)
}

// clampCode is code rounded onto the DAC's operating range.
// TRLC-LINKS: REQ-SDS-098
func clampCode(code float64) uint16 {
	return uint16(min(max(math.Round(code), engine.TrigCodeMin), engine.TrigCodeMax))
}

// SetTrigLevel puts the trigger comparator at v volts at the probe tip of
// source src: the nearest DAC step, within the DAC's range. It returns the
// level applied.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-212
func (l *Levels) SetTrigLevel(v float64, src int) float64 {
	c := l.eng.SetTrigLevelCode(clampCode(l.trigCodeOf(v, src)))
	l.put()
	return l.trigVoltsOf(c, src)
}

// TrigLevel is the comparator's level in volts at source src's tip; ok false
// while it was never set (the boot comparator, untouched).
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) TrigLevel(src int) (v float64, ok bool) {
	return l.TrigLevelIn(l.eng.Snapshot(), src)
}

// TrigLevelIn is TrigLevel in engine state st already read.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) TrigLevelIn(st engine.Stats, src int) (v float64, ok bool) {
	st = l.codesIn(st)
	if st.TrigCode == 0 {
		return 0, false
	}
	return l.trigVoltsOf(st.TrigCode, src), true
}

// TrigLevelOr is TrigLevel, or the level at v volts (as SetTrigLevel would
// place it) while it was never set.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) TrigLevelOr(v float64, src int) float64 {
	return l.TrigLevelOrIn(l.eng.Snapshot(), v, src)
}

// TrigLevelOrIn is TrigLevelOr in engine state st already read.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) TrigLevelOrIn(st engine.Stats, v float64, src int) float64 {
	if lv, ok := l.TrigLevelIn(st, src); ok {
		return lv
	}
	return l.trigVoltsOf(clampCode(l.trigCodeOf(v, src)), src)
}

// TrigStepsV is n steps of the level's global fit in volts at the BNC: a
// knob's nominal step, whatever the source's own calibration.
// TRLC-LINKS: REQ-SDS-098
func TrigStepsV(n int) float64 { return float64(n) / trigCPVFit }

// StepTrigLevel moves the comparator n DAC steps from where it is, or from
// the level at 0 V while it was never set (positive n raises the level),
// within the DAC's range, and returns the level applied.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-213
func (l *Levels) StepTrigLevel(n, src int) float64 {
	c := l.codesIn(l.eng.Snapshot()).TrigCode
	if c == 0 {
		c = clampCode(trigZeroFit)
	}
	if l.shown(1, src) < 0 {
		n = -n
	}
	// The code falls as the input's level rises.
	nc := min(max(int(c)-n, engine.TrigCodeMin), engine.TrigCodeMax)
	got := l.eng.SetTrigLevelCode(uint16(nc))
	l.put()
	return l.trigVoltsOf(got, src)
}

// TrigLevelGrid is the level's step and range at source src's tip now: one
// DAC step, the volts of the DAC's ends.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) TrigLevelGrid(src int) hal.Grid {
	a, b := l.trigVoltsOf(engine.TrigCodeMax, src), l.trigVoltsOf(engine.TrigCodeMin, src)
	lo, hi := min(a, b), max(a, b)
	return hal.Grid{Step: (hi - lo) / float64(engine.TrigCodeMax-engine.TrigCodeMin), Min: lo, Max: hi}
}

// SetTrigLevelCode stages comparator DAC code c as given: the web page's
// trigger control, which converts its drag to a code with the calibration
// the status document publishes. It returns the code staged.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-162
func (l *Levels) SetTrigLevelCode(c uint16) uint16 {
	got := l.eng.SetTrigLevelCode(c)
	l.put()
	return got
}

// TrigLevelSaved is a trigger level kept to put back exactly: here the
// comparator's DAC code. The zero value is no level (the boot comparator).
type TrigLevelSaved = instrument.TrigLevelSaved

// SaveTrigLevel keeps the comparator's level.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) SaveTrigLevel() TrigLevelSaved { return l.SaveTrigLevelIn(l.eng.Snapshot()) }

// RestoreTrigLevel puts a kept level back; the boot comparator's is left.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) RestoreTrigLevel(s TrigLevelSaved) {
	switch {
	case s.Word == instrument.TrigLevelShare:
		if l.m != nil {
			l.m.PlacePulse()
		}
	case s.Set():
		l.eng.SetTrigLevelCode(uint16(s.Word)) //nolint:gosec // G115: the word is the DAC code SaveTrigLevelIn kept
		l.put()
	}
}

// ResetTrigLevel is the default setup's level: 0 V on C1's calibration, the
// code truncated, not rounded.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) ResetTrigLevel() {
	l.eng.SetTrigLevelCode(uint16(l.trigCodeOf(0, 0)))
	l.put()
}

// SetOffset stages channel ch's offset at v volts at the BNC (the front end
// re-anchors it on every V/div change); it returns the offset applied, the
// staged DAC code's volts.
// TRLC-LINKS: REQ-SDS-095
func (l *Levels) SetOffset(ch int, v float64) float64 {
	if l.fe != nil {
		return l.fe.OffsetVolts(ch, l.fe.SetOffset(ch, v))
	}
	code := analog.OffsetCode(ch, v)
	l.eng.SetOffsetDAC(ch, code)
	return analog.OffsetVolts(ch, code)
}

// Offset is channel ch's applied offset in volts at the BNC (the staged DAC
// code's); 0 while it was never set (the inherited boot offset).
// TRLC-LINKS: REQ-SDS-095
func (l *Levels) Offset(ch int) float64 {
	st := l.eng.Snapshot()
	return l.offsetOf(ch, st)
}

// OffsetIn is Offset from engine state st already read.
// TRLC-LINKS: REQ-SDS-095
func (l *Levels) OffsetIn(ch int, st engine.Stats) float64 { return l.offsetOf(ch, st) }

// OffsetStagedIn is the volts of the offset DAC code staged in st for
// channel ch through the front end's law, code 0 (nothing staged since boot)
// included; 0 without a front end.
// TRLC-LINKS: REQ-SDS-095
func (l *Levels) OffsetStagedIn(ch int, st engine.Stats) float64 {
	st = l.codesIn(st)
	if l.fe == nil {
		return 0
	}
	return l.offsetVolts(ch, offCode(ch, st))
}

// offCode is the offset DAC code staged for channel ch in st.
// TRLC-LINKS: REQ-SDS-095
func offCode(ch int, st engine.Stats) uint16 {
	if ch == 1 {
		return st.OffC2
	}
	return st.OffC1
}

// offsetVolts is the staged DAC code of channel ch in volts: the front end's
// own word for it, which knows a V/div whose code is not staged yet.
// TRLC-LINKS: REQ-SDS-095
func (l *Levels) offsetVolts(ch int, code uint16) float64 {
	if fe, ok := l.fe.(interface {
		StagedOffsetV(ch int, code uint16) float64
	}); ok {
		return fe.StagedOffsetV(ch, code)
	}
	return l.fe.OffsetVolts(ch, code)
}

// offsetOf is channel ch's applied offset in st.
// TRLC-LINKS: REQ-SDS-095
func (l *Levels) offsetOf(ch int, st engine.Stats) float64 {
	st = l.codesIn(st)
	code := offCode(ch, st)
	if code == 0 {
		return 0
	}
	if l.fe != nil {
		return l.offsetVolts(ch, code)
	}
	return analog.OffsetVolts(ch, code)
}

// SaveTrigLevelIn keeps the level in engine state st already read: its code,
// or that it is a share of the swing.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) SaveTrigLevelIn(st engine.Stats) TrigLevelSaved {
	if _, share := l.running(); share {
		return TrigLevelSaved{Word: instrument.TrigLevelShare}
	}
	return TrigLevelSaved{Word: uint64(l.codesIn(st).TrigCode)}
}

// TrigStepsV is the package's TrigStepsV as the UI model's levels.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) TrigStepsV(n int) float64 { return TrigStepsV(n) }

// LevelWordV is the volts of a saved setup's level word (the comparator's
// DAC code) on the global fit, as the setup's summary names it.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-136
func (l *Levels) LevelWordV(word int) float64 {
	return engine.TrigLevelVolts(uint16(min(max(word, 1), 65535)))
}

// trigCal is a front end that gives the comparator's calibration at the
// BNC (*analog.FrontEnd): the engine's trigger map converts with it.
type trigCal interface {
	TrigCalActive(srcCh int) (zero, cpv float64)
}

// TrigLevelBNCIn is the comparator's level in engine state st in volts at
// source src's BNC, converted as the engine's trigger map converts it (the
// front end's calibration, or the global fit); ok false while it was never
// set. The display draws the level's marker from it, turned over with its trace.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-168
func (l *Levels) TrigLevelBNCIn(st engine.Stats, src int) (v float64, ok bool) {
	st = l.codesIn(st)
	if st.TrigCode == 0 {
		return 0, false
	}
	zero, cpv := trigZeroFit, trigCPVFit
	if tc, has := l.fe.(trigCal); has {
		if z, c := tc.TrigCalActive(src); c > 0 {
			zero, cpv = z, c
		}
	}
	return (zero - float64(st.TrigCode)) / cpv, true
}

// LevelCode is the comparator's DAC code for a level of v volts at source
// src's probe tip, within the DAC's range: the code a level this package
// projected comes back as exactly. The board stages it from the model's
// level.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) LevelCode(v float64, src int) uint16 { return clampCode(l.trigCodeOf(v, src)) }

// StagedCode is the comparator's DAC code for the model's trigger, 0 while no
// level was ever set.
// TRLC-LINKS: REQ-SDS-098
func (l *Levels) StagedCode() uint16 {
	st := l.m.State()
	switch {
	case !st.Trigger.LevelInVolts():
		return l.codesIn(l.eng.Snapshot()).TrigCode
	case !st.LevelSet:
		return 0
	}
	return l.LevelCode(st.Trigger.LevelV(), st.Trigger.Source().Index)
}

// codesIn is st, a snapshot of the controllers' controls, with the DAC
// codes the levels keep: over the engine its snapshot carries them; over
// the instrument model alone (ModelCodes) they are kept beside it. A pulse
// trigger at its share of the swing has the code of where the board has it.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-095
func (l *Levels) codesIn(st engine.Stats) engine.Stats {
	if c, ok := l.eng.(*ModelCodes); ok {
		st = c.overlay(st)
	}
	if _, share := l.running(); share {
		if v, ok := l.m.PlacedLevel(); ok {
			st.TrigCode = clampCode(l.trigCodeOf(v, st.TrigSource))
		}
	}
	return st
}

// CodesIn is st, a snapshot of the controllers' controls, with the DAC
// codes the levels keep (the comparator's and the offsets'): the engine's
// snapshot as it is, the instrument model's with ModelCodes' codes. The web
// status reads its codes and the level's volts from it.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-095, REQ-SDS-164
func (l *Levels) CodesIn(st engine.Stats) engine.Stats { return l.codesIn(st) }

// OffsetSet reports that channel ch's offset was set: its DAC code is
// staged (0 is the inherited boot offset, which a restore must not
// overwrite with an explicit 0 V).
// TRLC-LINKS: REQ-SDS-095, REQ-SDS-089
func (l *Levels) OffsetSet(ch int) bool {
	st := l.codesIn(l.eng.Snapshot())
	if ch&1 == 1 {
		return st.OffC2 != 0
	}
	return st.OffC1 != 0
}
