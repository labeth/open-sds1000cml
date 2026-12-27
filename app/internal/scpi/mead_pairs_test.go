// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"math"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/sample"
)

// leasedScope gives its sampled frame once samples are asked for.
type leasedScope struct {
	*fakeScope
	then *sample.Frame
	asks []time.Duration
}

// TRLC-LINKS: REQ-SDS-024
func (s *leasedScope) LeaseSamples(d time.Duration) {
	s.asks = append(s.asks, d)
	if s.then != nil {
		s.frame = s.then
	}
}

// sines is two channels' sines of a period of per samples, the second a
// quarter period late.
// TRLC-LINKS: REQ-SDS-024
func sines(n int, per float64) (a, b []uint8) {
	a, b = make([]uint8, n), make([]uint8, n)
	for i := range a {
		x := 2 * math.Pi * (float64(i) + .25) / per
		a[i], b[i] = uint8(math.Round(128+80*math.Sin(x))), uint8(math.Round(128+80*math.Sin(x-math.Pi/2)))
	}
	return a, b
}

// pairs is a live picture's extremes of c, per samples a bucket.
// TRLC-LINKS: REQ-SDS-024
func pairs(c []uint8, per int) []uint8 {
	out := make([]uint8, 0, 2*len(c)/per)
	for ; len(c) >= per; c = c[per:] {
		lo, hi := c[0], c[0]
		for _, v := range c[:per] {
			lo, hi = min(lo, v), max(hi, v)
		}
		out = append(out, lo, hi)
	}
	return out
}

// A phase between two channels of a running scope's live picture is measured on
// samples, asked for when it is; a scope that gives none answers no reading, not
// the 0 degrees of two bands that rise together.
// TRLC-LINKS: REQ-SDS-024
func TestMEADOfALivePicture(t *testing.T) {
	const n, bucket = 1 << 16, 32
	a, b := sines(n, 2.5*bucket) // a period in two and a half buckets
	pa, pb := pairs(a, bucket), pairs(b, bucket)
	live := &sample.Frame{SampleS: bucket / 2 * 1e-9, TriggerAt: 1000, WinPoints: len(pa), Content: sample.PeakPairs, Flags: sample.Ordered, Traces: []sample.Trace{{Codes8: pa, Valid: len(pa)}, {Ch: 1, Codes8: pb, Valid: len(pb)}}}
	sampled := &sample.Frame{SampleS: 1e-9, TriggerAt: 1000, WinPoints: n, Traces: []sample.Trace{{Codes8: a, Valid: n}, {Ch: 1, Codes8: b, Valid: n}}}
	h, fs := newH(t)
	fs.stats.Running, fs.frame = true, live
	sc := &leasedScope{fakeScope: fs}
	h.sc = sc
	if out := do(t, h, "C1-C2:MEAD? PHA"); out != "C1-C2:MEAD PHA,****\n" {
		t.Errorf("no samples to be had: %q", out)
	}
	at := time.Now()
	do(t, h, "C1-C2:MEAD? PHA")
	if d := time.Since(at); len(sc.asks) != 2 || sc.asks[1] <= 0 || d >= samplesWait {
		t.Errorf("asked again: %v after %v", sc.asks, d)
	}
	sc.then = sampled
	h.samplesAsked.Store(0) // much later
	if got := replyValue(t, do(t, h, "C1-C2:MEAD? PHA")); math.Abs(got-90) > 3 {
		t.Errorf("phase %g degrees, want 90", got)
	}
	// of a live picture that follows the signals the edges tell the delay
	a, b = sines(n, 200*bucket)
	pa, pb = pairs(a, bucket), pairs(b, bucket)
	slow := *live
	slow.Traces = []sample.Trace{{Codes8: pa, Valid: len(pa)}, {Ch: 1, Codes8: pb, Valid: len(pb)}}
	fs.frame, sc.then = &slow, nil
	if got := replyValue(t, do(t, h, "C1-C2:MEAD? PHA")); math.Abs(got-90) > 3 {
		t.Errorf("slow signals: phase %g degrees, want 90", got)
	}
}

// askedScope tells when samples are asked for, and gives none.
type askedScope struct {
	*fakeScope
	asked chan struct{}
}

// TRLC-LINKS: REQ-SDS-024
func (s askedScope) LeaseSamples(time.Duration) { close(s.asked) }

// While one session's question for a phase waits for samples another's is
// answered.
// TRLC-LINKS: REQ-SDS-024
func TestMEADHoldsNoOtherSession(t *testing.T) {
	c := make([]uint8, 64)
	h, fs := newH(t)
	fs.stats.Running = true
	fs.frame = &sample.Frame{SampleS: 1e-6, TriggerAt: 10, WinPoints: 64, Content: sample.PeakPairs, Flags: sample.Ordered, Traces: []sample.Trace{{Codes8: c, Valid: 64}, {Ch: 1, Codes8: c, Valid: 64}}}
	sc := askedScope{fs, make(chan struct{})}
	h.sc = sc
	phase := make(chan struct{})
	go func() {
		defer close(phase)
		h.HandleLine([]byte("C1-C2:MEAD? PHA\n"))
	}()
	<-sc.asked
	if out := do(t, h, "*IDN?"); out == "" {
		t.Error("*IDN? has no answer")
	}
	select {
	case <-phase:
		t.Error("*IDN? was answered only after the wait for samples")
	default:
	}
	<-phase
}
