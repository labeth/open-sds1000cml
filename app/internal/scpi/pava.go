// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"strings"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/measure"
	"github.com/labeth/open-dso-core/sample"
	core "github.com/labeth/open-dso-core/scpi"
	"github.com/labeth/open-dso-core/scpi/meas"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
)

// liveFront is the front end's live probe and coupling, when it offers them:
// the panel and web UI change both without touching this handler's shadows.
type liveFront interface {
	ProbeFactor(ch int) float64
	Coupling(ch int) int
}

// probe returns a channel's probe factor, live when the front end has it.
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) probe(ch int) float64 {
	if lf, ok := h.fe.(liveFront); ok {
		return lf.ProbeFactor(ch)
	}
	if h.attn[ch&1] > 0 {
		return h.attn[ch&1]
	}
	return 1
}

// coupling returns a channel's coupling mode, live when the front end has it.
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) coupling(ch int) int {
	if lf, ok := h.fe.(liveFront); ok {
		return lf.Coupling(ch)
	}
	switch h.cpl[ch&1] {
	case "A1M", "A50":
		return analog.CplAC
	case "GND":
		return analog.CplGND
	}
	return analog.CplDC
}

// pavaOrder is PAVA? ALL's parameter order: the core's legacy order.
var pavaOrder = func() []string {
	names := make([]string, len(meas.Params))
	for i, p := range meas.Params {
		names[i] = p.Name
	}
	return names
}()

// pava answers Cn:PAVA? <param> from the published frame with the same
// measurement code, scale, offset, probe and coupling as the screen. A value
// the record cannot support reads "****", as the vendor firmware does.
// TRLC-LINKS: REQ-SDS-021, REQ-SDS-024
func (h *Handler) pava(c *core.Call, ch int, arg string) error {
	param, known := meas.Lookup(arg)
	if !known && arg != "ALL" {
		return c.Error(core.ErrHeader)
	}
	core.WaitReading(c)
	if arg == "ALL" || arg == "MEAN" || arg == "RMS" {
		h.askMoments(ch)
	}
	r := h.measure(ch)
	header := chHeader(ch, "PAVA")
	if arg != "ALL" {
		c.Reply(header, arg+","+param.Legacy(r))
		return nil
	}
	// Every parameter from one measurement, in one buffer.
	var out strings.Builder
	out.Grow(400)
	out.WriteString("ALL")
	for i := range meas.Params {
		p := &meas.Params[i]
		out.WriteString(",")
		out.WriteString(p.Name)
		out.WriteString(",")
		out.WriteString(p.Legacy(r))
	}
	c.Reply(header, out.String())
	return nil
}

const (
	// momentsFor is how long after a question for a mean or an RMS they go on
	// being read of the live records: until the next one of a program that logs.
	momentsFor = 5 * time.Second
	// momentsWait is the longest the first question waits for a frame with them.
	momentsWait = time.Second
)

// askMoments has channel ch's mean and RMS read of the live records' samples,
// which they are only while asked for, and waits for a frame that has them: at
// the first question, and after a setting, until the captures at it are read. A
// scope that reads none is waited for once.
// TRLC-LINKS: REQ-SDS-021, REQ-SDS-024
func (h *Handler) askMoments(ch int) {
	x, ok := h.sc.(interface {
		LeaseMoments(d time.Duration) (first bool)
	})
	if !ok {
		return
	}
	if first := x.LeaseMoments(momentsFor); !first && h.noMoments.Load() {
		return
	}
	for end := time.Now().Add(momentsWait); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		due := false
		h.sc.WithFrame(func(f *sample.Frame) {
			if f != nil && f.Content == sample.PeakPairs {
				t := acq.TraceOf(f, ch)
				due = t != nil && !t.Unread && t.Moments.Read == 0
			}
		})
		if !due || !h.sc.Snapshot().Running {
			h.noMoments.Store(false)
			return
		}
	}
	h.noMoments.Store(true)
}

// measure measures channel ch on the published frame as the screen does;
// nil when there is nothing to measure.
// TRLC-LINKS: REQ-SDS-021, REQ-SDS-024
func (h *Handler) measure(ch int) *measure.Result {
	vdiv, offV, st := 1.0, 0.0, h.sc.Snapshot()
	if h.fe != nil {
		vdiv = h.fe.RangeV(ch & 1) // codes are on the analog range
		offV = h.lv.OffsetIn(ch, st)
	}
	probe := h.probe(ch)
	cpl := h.coupling(ch)
	var r *measure.Result
	h.sc.WithFrame(func(f *sample.Frame) {
		if f == nil || f.Len() == 0 || !f.Reads(st.Running, st.ScaleGen) {
			return
		}
		t := acq.TraceOf(f, ch)
		if t == nil {
			return
		}
		// The measurement reads the trace on the 8-bit view at its own codes
		// a division; a wider converter's words are measured as Q8.8 there.
		sig, q := t.Codes8, t.Precision
		if t.Format.Storage == sample.U16 {
			sig, q = t.View8(), nil
		}
		offV, vpc := h.taken(t, ch, offV*probe, vdiv/t.CodesPerDiv8()*probe) // at the probe tip
		valid := min(f.Len(), len(sig))
		if len(q) >= valid {
			q = q[:valid]
		} else {
			q = nil
		}
		from := 0
		if a, b := measure.Range(f); b-a < valid { // a roll view's captured stretch
			from, valid = a, b
			if q != nil {
				q = q[a:b]
			}
		}
		if t.Format.Storage == sample.U16 {
			r = measure.ComputeTrace(t, from, valid, vpc, offV, f.SampleS, cpl, f.Cond.Guard)
		} else {
			r = measure.ComputeAcquisition(sig[from:valid], q, vpc, offV, f.SampleS, cpl, f.Cond.Guard)
		}
		r = r.WithClip(measure.TraceClips(t, min(f.Len(), len(sig))))
		if r != nil && f.Content == sample.PeakPairs {
			r = r.OfEnvelope(f, ch, sig[from:valid], vpc, offV, f.SampleS, cpl)
		}
	})
	if r != nil && h.inverted(ch) {
		r = r.Inverted() // measure what the inverted trace shows
	}
	return r
}

// taken is the offset and the volts a code, at the probe tip, that trace t of
// channel ch was taken with; off and vpc, the settings' of now, when it reads
// alike (hal.ScaleOf): a stopped record keeps its volts whatever V/div, offset
// or probe factor is set since.
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) taken(t *sample.Trace, ch int, off, vpc float64) (ownOff, ownVpc float64) {
	l, ok := h.fe.(interface{ Ladder(ch int) []hal.Step })
	if !ok {
		return off, vpc
	}
	return hal.ScaleOf(t, acq.CodesPerDiv, l.Ladder(ch&1), h.probe(ch), off, vpc)
}

// pavaValue formats one parameter of a measurement; "****" when the record
// cannot support it.
// TRLC-LINKS: REQ-SDS-024
func pavaValue(arg string, r *measure.Result) string {
	p, ok := meas.Lookup(arg)
	if !ok {
		return meas.NoReading
	}
	return p.Legacy(r)
}
