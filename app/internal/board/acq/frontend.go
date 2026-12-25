// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/labeth/open-dso-core/hal"
)

// Previewer is a front end that says what a Set would apply without
// applying it (*analog.FrontEnd): the board stages with it, and applies
// the staged settings at the next Arm.
type Previewer interface {
	hal.FrontEnd
	Preview(ch int, c hal.Channel) (hal.Channel, error)
}

// Writer is a front end whose setters leave their hardware writes (the
// relays and gains) for the acquisition owner (*analog.FrontEnd): the
// board writes them while no capture is armed.
type Writer interface {
	Pending() bool
	Flush() (wrote bool, err error)
}

// Reverter is a Writer that gives up what it could not write (*analog.FrontEnd):
// its settings are those the hardware has again. changed: the user had asked
// for others.
type Reverter interface {
	Revert() (changed bool)
}

// Trimmer is a front end whose calibration carries a digital gain trim per
// channel and range (*analog.FrontEnd, from the calibration file): the
// factor a reading's nominal volts are off by, at vdiv volts/div at the BNC.
type Trimmer interface {
	GainTrim(ch int, vdiv float64) float64
}

// Zoomer is a front end with V/div steps that are a display zoom of a coarser
// analog range (*analog.FrontEnd's 2 and 5 mV/div): the zoom of the step at
// vdiv volts/div at the BNC.
type Zoomer interface {
	ZoomAt(vdiv float64) int
}

// frontEndFacet is the analog front end behind the HAL's staging: Set
// stages a channel's setting (snapped, or refused, by the front end's
// Preview), Get reads what is applied, and Acquirer.Arm applies what is
// staged before it arms. A front end without Preview applies at Set.
type frontEndFacet struct {
	hal.FrontEnd
	pv Previewer // nil: Set applies at once
	w  Writer    // nil: the front end writes its hardware itself
	tr Trimmer   // nil: no gain trim
	zo Zoomer    // nil: every step runs its own range

	mu      sync.Mutex
	staged  []hal.Channel // a channel's staged setting
	has     []bool        // whether staged[ch] holds one
	staging atomic.Bool   // some has[ch]: the owner's reads of the pending state skip the lock otherwise
}

// newFrontEndFacet stages over fe.
// TRLC-LINKS: REQ-SDS-015
func newFrontEndFacet(fe hal.FrontEnd) *frontEndFacet {
	f := &frontEndFacet{FrontEnd: fe, staged: make([]hal.Channel, 2), has: make([]bool, 2)}
	f.pv, _ = fe.(Previewer)
	f.w, _ = fe.(Writer)
	f.tr, _ = fe.(Trimmer)
	f.zo, _ = fe.(Zoomer)
	return f
}

// codesPerDiv is channel ch's record codes a division at setting c: the
// nominal CodesPerDiv over the front end's gain trim at c's range, and over
// the step's display zoom, as a zoomed step's codes are of the coarser range.
// The volts a code every scale of the board states is c's V/div over it.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-091
func (f *frontEndFacet) codesPerDiv(ch int, c hal.Channel) float64 {
	cpd := float64(CodesPerDiv)
	if !(c.VoltsDiv > 0) {
		return cpd
	}
	p := c.Probe
	if !(p > 0) {
		p = 1
	}
	if f.zo != nil {
		cpd /= float64(max(f.zo.ZoomAt(c.VoltsDiv/p), 1))
	}
	if f.tr != nil {
		if t := f.tr.GainTrim(ch&1, c.VoltsDiv/p); t > 0 {
			cpd /= t
		}
	}
	return cpd
}

// Set stages c for channel ch and returns what the next Arm applies: the
// front end's snapped values, or its refusal (which leaves what was
// staged). A setting equal to what is applied stages nothing. COMMIT.
// TRLC-LINKS: REQ-SDS-015, REQ-SDS-095, REQ-SDS-096, REQ-SDS-097
func (f *frontEndFacet) Set(ch int, c hal.Channel) (hal.Channel, error) {
	if f.pv == nil {
		return f.FrontEnd.Set(ch, c)
	}
	got, err := f.pv.Preview(ch, c)
	if err != nil {
		return f.pending(ch), err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.staged[ch], f.has[ch] = got, got != f.Get(ch)
	f.staging.Store(slices.Contains(f.has, true))
	return got, nil
}

// pending is channel ch as the next Arm leaves it: its staged setting, or
// what is applied.
// TRLC-LINKS: REQ-SDS-015
func (f *frontEndFacet) pending(ch int) hal.Channel {
	if !f.staging.Load() {
		return f.Get(ch)
	}
	f.mu.Lock()
	if ch >= 0 && ch < len(f.has) && f.has[ch] {
		c := f.staged[ch]
		f.mu.Unlock()
		return c
	}
	f.mu.Unlock()
	return f.Get(ch)
}

// applied is channel ch as the hardware has it.
// TRLC-LINKS: REQ-SDS-015
func (f *frontEndFacet) applied(ch int) hal.Channel { return f.Get(ch) }

// commit applies what is staged and reports whether anything was. OWNER.
// TRLC-LINKS: REQ-SDS-015
func (f *frontEndFacet) commit() (bool, error) {
	if !f.staging.Load() {
		return false, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	defer f.staging.Store(false)
	applied := false
	var errs error // one channel's refusal does not hold back the other's setting
	for ch := range f.has {
		if !f.has[ch] {
			continue
		}
		f.has[ch], applied = false, true
		if _, err := f.FrontEnd.Set(ch, f.staged[ch]); err != nil {
			errs = errors.Join(errs, err)
		}
	}
	return applied, errs
}

// pendingWrite reports that the front end has a hardware write due: a
// setting staged here, or one its own setters left. ANY.
// TRLC-LINKS: REQ-SDS-015
func (f *frontEndFacet) pendingWrite() bool {
	return f.staging.Load() || f.w != nil && f.w.Pending()
}

// write applies what is staged and writes the front end's due hardware
// words, and reports whether anything reached the hardware. OWNER, with
// no capture armed.
// TRLC-LINKS: REQ-SDS-015
func (f *frontEndFacet) write() (bool, error) {
	applied, err := f.commit()
	if f.w == nil {
		return applied, err
	}
	wrote, werr := f.w.Flush()
	return applied || wrote, errors.Join(err, werr)
}

// noFrontEnd stands for a front end that cannot be reached: every channel
// keeps the nominal 1 V/div, DC coupled without offset, that a record's codes
// are then read at (frontEndAs).
type noFrontEnd struct{}

// TRLC-LINKS: REQ-SDS-001, REQ-SDS-015
func (noFrontEnd) Set(_ int, c hal.Channel) (hal.Channel, error) {
	c.VoltsDiv, c.OffsetV, c.Coupling, c.BWLimit = 1, 0, hal.DC, 0
	return c, nil
}

// TRLC-LINKS: REQ-SDS-001
func (noFrontEnd) Get(int) hal.Channel {
	return hal.Channel{On: true, VoltsDiv: 1, Probe: 1, Impedance: 1e6}
}

// TRLC-LINKS: REQ-SDS-001
func (noFrontEnd) Ladder(int) []hal.Step { return []hal.Step{{VoltsDiv: 1, Zoom: 1}} }

// TRLC-LINKS: REQ-SDS-001
func (noFrontEnd) OffsetGrid(int) hal.Grid { return hal.Grid{} }

// TRLC-LINKS: REQ-SDS-001
func (noFrontEnd) Couplings(int) []hal.CouplingOption {
	return []hal.CouplingOption{{Coupling: hal.DC}}
}

// TRLC-LINKS: REQ-SDS-001
func (noFrontEnd) Calibration() hal.CalSource { return hal.CalSource{Source: "none"} }

// TRLC-LINKS: REQ-SDS-001
func (noFrontEnd) SelfCal(context.Context, func(float64)) (hal.CalReport, error) {
	return hal.CalReport{}, hal.Refuse("self-calibration", "the analog front end does not answer")
}
