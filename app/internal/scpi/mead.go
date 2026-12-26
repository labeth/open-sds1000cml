// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"fmt"
	"math"
	"time"

	"github.com/labeth/open-dso-core/dsp"
	"github.com/labeth/open-dso-core/measure"
	"github.com/labeth/open-dso-core/sample"
	core "github.com/labeth/open-dso-core/scpi"
	"github.com/labeth/open-dso-core/scpi/meas"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
)

// findEdges is a channel's mid-swing crossings on the 8-bit view.
// TRLC-LINKS: REQ-SDS-024
func findEdges(c []uint8) *meas.Edges { return meas.FindEdges(c) }

// mead answers Ca-Cb:MEAD? <param>: edge delays between the two channels on
// the published frame (PHA in degrees over A's period, SKEW between the
// rising edges nearest the trigger). A clipped channel's middle is not the
// signal's, so its edges tell no delay; nor do a live picture's extremes that
// do not follow the signals (a phase of one period in one bucket read 0).
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) mead(c *core.Call, a, b int, arg string) error {
	if !meas.IsDelay(arg) {
		return c.Error(core.ErrHeader)
	}
	value, ok := 0.0, false
	core.WaitReading(c)
	h.askSamples()
	st := h.sc.Snapshot()
	h.sc.WithFrame(func(f *sample.Frame) {
		if f == nil || !f.Reads(st.Running, st.ScaleGen) || a >= len(f.Traces) || b >= len(f.Traces) || !measure.Resolves(f, a, b) {
			return
		}
		for _, ch := range [2]int{a, b} {
			if lo, hi := measure.TraceClips(&f.Traces[ch], f.Len()); lo || hi {
				return
			}
		}
		// Both channels' edges on the 8-bit view, of a roll's longest stretch without a gap.
		from, to := measure.Range(f)
		x, y, trig := view8(&f.Traces[a]), view8(&f.Traces[b]), f.TriggerAt
		if len(x) < to || len(y) < to {
			return
		}
		if trig >= 0 {
			trig = max(trig-float64(from), 0)
		}
		value, ok = meas.Delay(arg, x[from:to], y[from:to], to-from, f.SampleS, trig)
	})
	unit := "S"
	if arg == "PHA" {
		unit = ""
	}
	v := meas.NoReading
	if ok {
		v = fmt.Sprintf("%.6E%s", value, unit)
	}
	c.Reply(fmt.Sprintf("C%d-C%d:MEAD", a+1, b+1), arg+","+v)
	return nil
}

const (
	// samplesFor is how long after a question samples go on being recorded, for
	// the next one of a program that logs.
	samplesFor = 5 * time.Second
	// samplesWait is the longest the first question waits for a record of them.
	samplesWait = time.Second
)

// askSamples asks for sampled records, where the running scope publishes a live
// picture's extremes, and waits for one. A scope that gave none is not waited
// for again while it is asked.
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) askSamples() {
	pairs := func() (is bool) {
		h.sc.WithFrame(func(f *sample.Frame) { is = f != nil && f.Content == sample.PeakPairs })
		return is && h.sc.Snapshot().Running
	}
	x, ok := h.sc.(interface{ LeaseSamples(time.Duration) })
	if !ok {
		return
	}
	now := time.Now()
	asked := now.UnixNano()-h.samplesAsked.Swap(now.UnixNano()) < int64(samplesFor)
	x.LeaseSamples(samplesFor)
	if asked && h.noSamples.Load() {
		return
	}
	for end := now.Add(samplesWait); pairs(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			h.noSamples.Store(true)
			return
		}
	}
	h.noSamples.Store(false)
}

// cursorReader is a Display whose manual cursors can be read (CRVA?).
type cursorReader interface {
	CursorState() (on bool, typ int, x, y [2]float64)
}

// crva answers Cn:CRVA? HREL|VREL from the panel's manual cursors, in the
// LCD readout's own mapping (10 time divisions, 8 voltage divisions at the
// displayed V/div): HREL = dt, 1/dt and the channel's volts at both time
// cursors, **** where a live picture is a band there (measure.CodeAt); VREL = dV and both cursor levels. OFF when the cursors are off. The
// volts are the channel's as drawn, coupled and inverted, as the panel reads them.
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) crva(c *core.Call, ch int, arg string) error {
	header := chHeader(ch, "CRVA")
	if arg != "HREL" && arg != "VREL" {
		return c.Error(core.ErrHeader)
	}
	cr, ok := h.disp.(cursorReader)
	if !ok {
		return c.Error(core.ErrDataOutOfRange)
	}
	on, _, x, y := cr.CursorState()
	if !on {
		c.Reply(header, "OFF")
		return nil
	}
	if arg == "HREL" { // it reads the trace
		core.WaitReading(c)
	}
	probe := h.probe(ch)
	vdiv, dispVdiv := 1.0, 1.0
	st := h.sc.Snapshot()
	offV, cpl, inv := 0.0, h.coupling(ch), h.Inverted()[ch&1]
	// TRLC-LINKS: REQ-SDS-024
	shown := func(v float64) string {
		if inv {
			v = 0 - v
		}
		return sciV(v)
	}
	if h.fe != nil {
		// a cursor's grid position is in volts through the gain trim
		vdiv, dispVdiv = h.fe.RangeV(ch&1), h.fe.VdivV(ch&1)*h.fe.Trim(ch&1)
		offV = h.lv.OffsetIn(ch, st)
	}
	if arg == "VREL" {
		if cpl != dsp.CoupleDC { // a coupled trace is drawn about the centre
			offV = 0
		}
		// TRLC-LINKS: REQ-SDS-024
		level := func(fy float64) float64 {
			if inv { // drawn mirrored about the centre
				fy = 1 - fy
			}
			return (0.5-fy)*8*dispVdiv*probe - offV*probe
		}
		v0, v1 := level(y[0]), level(y[1])
		c.Reply(header, fmt.Sprintf("VREL,%s,%s,%s", shown(v1-v0), shown(v0), shown(v1)))
		return nil
	}
	tdiv, posFrac := st.TdivS, st.TrigPosFrac
	if !(posFrac >= 0 && posFrac <= 1) {
		posFrac = .5
	}
	dt := (x[1] - x[0]) * 10 * tdiv
	val := [2]string{meas.NoReading, meas.NoReading}
	h.sc.WithFrame(func(f *sample.Frame) {
		if f == nil || !f.Reads(st.Running, st.ScaleGen) || f.Len() < 2 || f.WinPoints < 2 {
			return
		}
		t := acq.TraceOf(f, ch)
		if t == nil {
			return
		}
		sig, cpd := view8(t), t.CodesPerDiv8()
		if len(sig) < f.Len() {
			return
		}
		off, vpc := h.taken(t, ch, offV*probe, vdiv/cpd*probe)
		if cpl != dsp.CoupleDC {
			sig, off = dsp.CoupleDisplay(sig[:f.Len()], cpl), 0
		}
		centre := f.TriggerAt
		if centre < 0 {
			centre = float64(f.Len()) * posFrac
		}
		for k := range val {
			code, is := measure.CodeAt(f, ch, sig, centre+(x[k]-posFrac)*float64(f.WinPoints))
			if is == measure.AtValue {
				val[k] = shown((code-sample.Mid8)*vpc - off)
			}
		}
	})
	rate := meas.NoReading
	if dt != 0 {
		rate = fmt.Sprintf("%.2EHz", 1/math.Abs(dt))
	}
	c.Reply(header, fmt.Sprintf("HREL,%s,%s,%s,%s", sciS(dt), rate, val[0], val[1]))
	return nil
}

// view8 is trace t's codes on the 8-bit view: 8-bit codes as they are (their
// whole slice), wider words mapped.
// TRLC-LINKS: REQ-SDS-024
func view8(t *sample.Trace) []uint8 {
	if t.Format.Storage == sample.U16 {
		return t.View8()
	}
	return t.Codes8
}
