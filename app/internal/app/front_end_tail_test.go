// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/bus"
)

// tailBus is a panel plane that notes when an offset DAC was last written.
type tailBus struct {
	nullBus
	at *atomic.Pointer[time.Time]
}

func (b tailBus) Write(plane uint8, sel, v uint16) error {
	if slices.Contains([]uint16{0x30, 0x31}, sel) && plane == bus.PlaneCS3 {
		now := time.Now()
		b.at.Store(&now)
	}
	return b.nullBus.Write(plane, sel, v)
}

// What is shown, measured and kept after a V/div or an offset change
// is of a front end at rest: no live picture, mean or single
// record has the tail the trace comes to rest with. (Seen on the scope: the mean
// was read of the first capture, 5 codes off, and stood for 2 s.)
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-015, REQ-SDS-024
func TestNoRecordHoldsTheFrontEndsTail(t *testing.T) {
	var wrote atomic.Pointer[time.Time]
	m := &sram{every: true}
	m.signal = func(_ uint32, ns float64) float64 { // 20 codes high a fifth of the time, else as low; the tail as on the scope
		v := -20.0
		if x := ns / 97e3; x-math.Floor(x) < .2 {
			v = 20
		}
		if at := wrote.Load(); at != nil {
			word := 4 * float64(uint64(1)<<m.cfg.DecimationLog2)
			if m.cfg.DecimationLog2 != 0 {
				word /= 2
			}
			since := m.at.Sub(*at).Seconds()*1e3 + (ns+float64(m.cfg.PreWords)*word)/1e6 // ms
			v += 50 * math.Exp(-max(since, 0)/1.5)
		}
		return v
	}
	r := rigOn(t, m, tailBus{at: &wrote}, rigImages{m: m})
	r.set(func(s *instrument.State) { s.Running, s.TimeDivS = true, 100e-6 })
	n := r.seq()
	r.after(n+2, "live picture", func(f *sample.Frame) bool { return f.Content == sample.PeakPairs })

	means, whole1 := 0, 0
	look := func(what string, d time.Duration, done func(*sample.Frame) bool) {
		t.Helper()
		last := r.seq()
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(time.Millisecond) {
			stop := false
			r.Model.LeaseMoments(time.Second)
			r.Frames.WithFrame(func(f *sample.Frame) {
				if f == nil || f.Seq == last {
					return
				}
				last = f.Seq
				tr := &f.Traces[0]
				hi := slices.Max(tr.View8()[:min(f.Len(), len(tr.View8()))])
				if hi > 128+21 {
					t.Errorf("%s: frame %d reaches code %d, want 148", what, f.Seq, hi)
				}
				if mo := tr.Moments; mo.Read != 0 {
					if means++; math.Abs(mo.Mean-116) > 1 {
						t.Errorf("%s: frame %d has a mean of %.1f codes, want 116", what, f.Seq, mo.Mean)
					}
				}
				stop = done != nil && done(f)
			})
			if stop {
				whole1++
				return
			}
		}
	}
	vdiv := func(v float64) { r.set(func(s *instrument.State) { s.Channels[0].VoltsDiv = v }) }
	for _, v := range []float64{2, 1, 2, .5} {
		vdiv(v)
		look("a V/div", 400*time.Millisecond, nil)
	}
	for _, v := range []float64{.5, -.3, 0} {
		r.set(func(s *instrument.State) { s.Channels[0].OffsetV = v })
		look("an offset", 400*time.Millisecond, nil)
	}
	reply := string(r.c.scpi.HandleLine([]byte("C1:PAVA? MEAN\n")))
	if strings.Contains(reply, "*") {
		t.Errorf("the mean over SCPI: %q", reply)
	}
	for _, v := range []float64{1, 2, 1} { // SINGLE at once after the change
		vdiv(v)
		r.Model.SetSingle()
		look("a single", 10*time.Second, whole)
		r.set(func(s *instrument.State) { s.Running = true })
		look("running again", 200*time.Millisecond, nil)
	}
	if means < 10 || whole1 != 3 || wrote.Load() == nil {
		t.Errorf("%d means and %d single records seen", means, whole1)
	}
}
