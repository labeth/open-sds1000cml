// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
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

// tailRig is the application on a square of 40 codes, high a fifth of the time,
// whose front end comes to rest after an offset DAC write as the scope's does.
func tailRig(t *testing.T) (r *recordRig, wrote *atomic.Pointer[time.Time]) {
	t.Helper()
	wrote = &atomic.Pointer[time.Time]{}
	m := &sram{every: true}
	var tailAt *time.Time
	var tailOf time.Time
	var tailNs, tail float64
	m.signal = func(_ uint32, ns float64) float64 {
		v := -20.0
		if x := ns / 97e3; x-math.Floor(x) < .2 {
			v = 20
		}
		at := wrote.Load()
		if at == nil {
			return v
		}
		if tailAt != at || tailOf != m.at || math.Abs(ns-tailNs) > 2e3 { // worked out once in 2 us, for the reads' speed
			word := 4 * float64(uint64(1)<<m.cfg.DecimationLog2)
			if m.cfg.DecimationLog2 != 0 {
				word /= 2
			}
			since := m.at.Sub(*at).Seconds()*1e3 + (ns+float64(m.cfg.PreWords)*word)/1e6 // ms
			tailAt, tailOf, tailNs, tail = at, m.at, ns, 50*math.Exp(-max(since, 0)/1.5)
		}
		return v + tail
	}
	r = rigOn(t, m, tailBus{at: wrote}, rigImages{m: m})
	r.set(func(s *instrument.State) { s.Running, s.TimeDivS = true, 100e-6 })
	n := r.seq()
	r.after(n+2, "live picture", func(f *sample.Frame) bool { return f.Content == sample.PeakPairs && !f.Status.Unsettled })
	return r, wrote
}

// What is measured, averaged and kept after a V/div or an offset change is of a
// front end at rest: no reading, average, single or stopped record has the tail
// the trace comes to rest with. A picture taken meanwhile is drawn, and says so.
// (Seen on the scope: the mean was read of the first capture, 5 codes off, and
// stood for 2 s.)
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-015, REQ-SDS-024
func TestNoReadingHoldsTheFrontEndsTail(t *testing.T) {
	r, wrote := tailRig(t)
	means, drawn := 0, 0
	const comes = 2 * time.Minute // for what must be seen: a race build on a busy host takes 10 s for a stopped record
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
				if f.Status.Unsettled {
					if drawn++; tr.Moments.Read != 0 || !f.Traces[1].Unread && f.Traces[1].Moments.Read != 0 {
						t.Errorf("%s: frame %d, taken while the input settled, is measured: %+v", what, f.Seq, tr.Moments)
					}
					return
				}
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
				return
			}
		}
		if done != nil {
			t.Errorf("%s: not seen", what)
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
	pava := func(name string) float64 { // asked again after a "****", which a capture that takes over a second gives
		for end := time.Now().Add(30 * time.Second); ; {
			reply := strings.TrimSpace(string(r.c.scpi.HandleLine([]byte("C1:PAVA? " + name + "\n"))))
			_, val, _ := strings.Cut(reply, name+",")
			got, err := strconv.ParseFloat(strings.TrimSuffix(val, "V"), 64)
			if err == nil {
				return got
			}
			if val != "****" || time.Now().After(end) {
				t.Errorf("%s over SCPI: %q", name, reply)
				return math.NaN()
			}
		}
	}
	for _, p := range []struct {
		name  string
		codes float64
	}{{"MEAN", -12}, {"RMS", 20}, {"PKPK", 40}, {"MAX", 20}, {"MIN", -20}, {"AMPL", 40}} { // asked at once: the answer is of the new V/div
		for _, v := range []float64{1, 5, .5} {
			vdiv(v)
			if got, want := pava(p.name), p.codes/25*v; !(math.Abs(got-want) <= 1.0/25*v) {
				t.Errorf("%s over SCPI at once after %g V/div: %.3f V, want %.3f V", p.name, v, got, want)
			}
		}
	}
	keep := func(f *sample.Frame) bool { return whole(f) && !r.Model.Snapshot().Running }
	for _, v := range []float64{1, 2, 1} { // SINGLE, and STOP, at once after the change
		vdiv(v)
		r.Model.SetSingle()
		look("a single", comes, keep)
		r.set(func(s *instrument.State) { s.Running = true })
		look("running again", 200*time.Millisecond, nil)
		n := drawn
		for i := 0; n == drawn && i < 50; i++ {
			vdiv([2]float64{2, 5}[i%2])
			look("a V/div before a stop", 20*time.Millisecond, nil)
		}
		r.set(func(s *instrument.State) { s.Running = false })
		look("a stop", comes, keep)
		r.set(func(s *instrument.State) { s.Running = true })
		look("running after it", 200*time.Millisecond, nil)
	}
	r.set(func(s *instrument.State) { s.Mode, s.Averages = hal.Average, 4 })
	for _, v := range []float64{2, 1} {
		vdiv(v)
		look("an average", 400*time.Millisecond, nil)
	}
	r.set(func(s *instrument.State) { s.Mode = hal.Normal })
	for i, end := 0, time.Now().Add(comes); (means < 10 || drawn < 5) && time.Now().Before(end); i++ { // a slow host's few captures
		vdiv([2]float64{2, 1}[i%2])
		look("a V/div again", 400*time.Millisecond, nil)
	}
	r.set(func(s *instrument.State) { s.Mode = hal.Average })
	n := r.seq()
	vdiv(2)
	look("an average before a stop", 20*time.Millisecond, nil)
	r.set(func(s *instrument.State) { s.Running = false })
	for end, settled := time.Now().Add(comes), false; !settled && time.Now().Before(end); time.Sleep(time.Millisecond) {
		r.Frames.WithFrame(func(f *sample.Frame) { settled = f.Seq > n && !f.Status.Unsettled })
	}
	time.Sleep(500 * time.Millisecond) // and it stays so
	r.Frames.WithFrame(func(f *sample.Frame) {
		if f.Status.Unsettled || slices.Max(f.Traces[0].View8()) > 128+21 {
			t.Errorf("the average a stop left: unsettled %v, up to code %d", f.Status.Unsettled, slices.Max(f.Traces[0].View8()))
		}
	})
	if means < 10 || drawn < 5 || wrote.Load() == nil {
		t.Errorf("%d means and %d pictures of the settling seen", means, drawn)
	}
}

// The picture follows a knob: with 20 detents a second of V/div or offset there
// are about as many captures as with as many of a setting that moves nothing in
// the front end. (Waited out before each capture, the settling left one picture
// in two seconds.)
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-015
func TestThePictureFollowsAKnob(t *testing.T) {
	r, _ := tailRig(t)
	// the settings take turns, so that a host busy for a while is as busy for each
	names := [3]string{"horizontal", "V/div", "offset"}
	detents := [3]func(s *instrument.State, i int){
		func(s *instrument.State, i int) { s.DelayS = float64(i%2) * 100e-6 },
		func(s *instrument.State, i int) { s.Channels[0].VoltsDiv = 1 + float64(i%2) },
		func(s *instrument.State, i int) { s.Channels[0].OffsetV = float64(i%2) * .2 },
	}
	var shown [3]uint64
	for i := range 60 * len(detents) {
		k, n := i/10%len(detents), i%10
		if n == 0 {
			time.Sleep(100 * time.Millisecond)
		}
		was := r.Model.Snapshot().Published
		r.set(func(s *instrument.State) { detents[k](s, n+1) })
		time.Sleep(50 * time.Millisecond)
		shown[k] += r.Model.Snapshot().Published - was
	}
	t.Logf("pictures of 60 detents: %v %d", names, shown)
	if !raceBuild && (shown[1]*2 < shown[0] || shown[2]*2 < shown[0]) {
		t.Errorf("pictures of 60 detents in 3 s: %v %d", names, shown)
	}
}
