// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"fmt"
	"math"
	"time"

	"github.com/labeth/open-dso-core/measure"
	"github.com/labeth/open-dso-core/sample"
	core "github.com/labeth/open-dso-core/scpi"
	"github.com/labeth/open-dso-core/scpi/meas"
	"github.com/labeth/open-dso-core/uimodel"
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
	h.askSamples(c)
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
// for again while it is asked. Other sessions go on meanwhile.
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) askSamples(c *core.Call) {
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
	pause := func() { time.Sleep(5 * time.Millisecond) }
	for end := now.Add(samplesWait); pairs(); c.Unlocked(pause) {
		if time.Now().After(end) {
			h.noSamples.Store(true)
			return
		}
	}
	h.noSamples.Store(false)
}

// cursorReader is a Display whose manual cursors can be read (CRVA?).
type cursorReader interface {
	CursorReadout(ch int) uimodel.CursorReadout
}

// crva answers Cn:CRVA? HREL|VREL with the panel's own reading of its manual
// cursors, zoomed and on a stopped record too: HREL = dt, 1/dt and the channel's
// volts at both time cursors, **** where a live picture is a band there; VREL = dV and both cursor levels. OFF when the
// cursors are off.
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
	r := cr.CursorReadout(ch)
	if !r.On {
		c.Reply(header, "OFF")
		return nil
	}
	if arg == "VREL" {
		c.Reply(header, fmt.Sprintf("VREL,%s,%s,%s", readV(r.Level[1]-r.Level[0]), readV(r.Level[0]), readV(r.Level[1])))
		return nil
	}
	core.WaitReading(c) // it reads the trace
	r = cr.CursorReadout(ch)
	dt, rate := r.Time[1]-r.Time[0], meas.NoReading
	if dt != 0 {
		rate = fmt.Sprintf("%.2EHz", 1/math.Abs(dt))
	}
	c.Reply(header, fmt.Sprintf("HREL,%s,%s,%s,%s", sciS(dt), rate, readV(r.Trace[0]), readV(r.Trace[1])))
	return nil
}

// readV is v volts, or that there are none to tell.
// TRLC-LINKS: REQ-SDS-024
func readV(v float64) string {
	if math.IsNaN(v) {
		return meas.NoReading
	}
	return sciV(v)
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
