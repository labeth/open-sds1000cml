// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/framecalc"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// Peak detect is in effect where every sample is stored. At a decimated
// timebase, whose triggered records of this scope have no extremes, it is said
// not to be available, once and with the reason; the page's status and the
// touch layout's choice have Normal then, which is what is recorded; the
// choice comes back with a faster timebase.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-010
func TestPeakDetectWhereThereIsNone(t *testing.T) {
	r := newRecordRig(t, noisy)
	said := make(chan string, 100)
	r.Model.OnRefused(func(err error) { said <- err.Error() })
	type status struct {
		Why string `json:"peak_why"`
	}
	why := func(want bool) string {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			var s status
			if err := json.Unmarshal([]byte(r.get("/api/status")), &s); err != nil {
				t.Fatal(err)
			}
			if (s.Why != "") == want {
				return s.Why
			}
			if time.Now().After(end) {
				t.Fatalf("the status says %q", s.Why)
			}
		}
	}
	r.set(func(s *instrument.State) {
		s.Mode, s.TimeDivS, s.Sweep, s.Running = hal.PeakDetect, 100e-6, hal.NormalSweep, true
	})
	r.run()
	why(false)
	if len(said) != 0 {
		t.Fatalf("at full rate: %q", <-said)
	}
	for _, tdiv := range []float64{500e-6, 5e-3, 50e-3} {
		r.set(func(s *instrument.State) { s.TimeDivS = tdiv })
		if w := why(true); !strings.HasPrefix(w, "not available at 500 us/div and slower") {
			t.Errorf("%g s/div: %q", tdiv, w)
		}
		r.after(r.seq()+3, "picture", func(f *sample.Frame) bool { return f.Snapshot.TdivS == tdiv })
	}
	if len(said) != 1 {
		t.Errorf("said %d times", len(said))
	}
	r.set(func(s *instrument.State) { s.TimeDivS = 100e-6 })
	why(false)
	if m := r.Model.Snapshot().AcqMode; m != 3 {
		t.Errorf("back at the full rate the mode is %d", m)
	}
}

// peakFabric is the fabric with the stream image, and the worker's bus: a stream of
// extremes that a pulse of one bucket crosses every pulseEvery words. Each look finds
// lookWords more of them.
type peakFabric struct {
	*sram
	nullBus
	on     bool
	n      uint32 // converter snapshots
	first  uint64
	words  []byte
	mark   sramcapture.StreamMarkRead
	starts atomic.Int32
	ends   atomic.Int32
}

const (
	pulseEvery = 40000
	lookWords  = 4096
)

// peakImages are the general and the stream image.
type peakImages struct{ rigImages }

func (peakImages) LoadStream() error { return nil }
func (peakImages) HasStream() bool   { return true }

func (p *peakFabric) Snapshot(context.Context) (s [10]uint8, _ error) {
	p.n++
	for i := range s {
		s[i] = byte(p.n + uint32(i)) // the converters move
	}
	return s, nil
}

func (p *peakFabric) StartStreamMarked(_ context.Context, _ sramcapture.Config, m sramcapture.StreamMarkMode) error {
	p.on, p.first, p.words, p.mark = m.Peak && m.Rise, 0, nil, sramcapture.StreamMarkRead{}
	p.starts.Add(1)
	return nil
}

func (p *peakFabric) StopStream(context.Context) error { p.on = false; p.ends.Add(1); return nil }

func (p *peakFabric) SetStreamMarks(int, uint8, uint8, sramcapture.StreamMarkMode) error { return nil }

func (p *peakFabric) StreamMarks() (sramcapture.StreamMarkRead, error) { return p.mark, nil }

func (p *peakFabric) HoldIsolatedStreamRing() error { return nil }

func (p *peakFabric) SetIsolatedStreamPump(bool) (bool, error) { return true, nil }

func (p *peakFabric) ReadIsolatedStream([]byte) (uint64, int, bool, error) { return 0, 0, true, nil }

func (p *peakFabric) PeekIsolatedStream(release int) (uint64, []byte, []byte, error) {
	p.first, p.words = p.first+uint64(release/4), p.words[release:]
	for range lookWords {
		at, hi := p.first+uint64(len(p.words)/4), byte(101)
		if at%pulseEvery == pulseEvery-1 {
			hi = 250
			p.mark.RiseCount, p.mark.RiseWord = p.mark.RiseCount+1, uint32(at)
		}
		p.words = append(p.words, 100, 100, hi, hi)
	}
	return p.first, p.words, nil, nil
}

// Where the SRAM holds no extremes, peak detect captures them from the stream image's
// stream: the picture is pairs with the trigger's pulse in it, though that is one
// bucket long; a STOP shows the whole capture and ends the stream.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035, REQ-SDS-164
func TestPeakDetectFromTheStream(t *testing.T) {
	m := &sram{signal: noisy}
	p := &peakFabric{sram: m}
	r := rigOn(t, p, p, peakImages{rigImages{m: m}})
	peaks := func(tdiv float64) func(*sample.Frame) bool {
		return func(f *sample.Frame) bool {
			if f.Snapshot.TdivS != tdiv || f.Content != sample.PeakPairs || !f.Status.Triggered || f.TriggerAt < 0 {
				return false
			}
			i, c := int(f.TriggerAt)&^1, f.Codes8(0)
			return max(c[i], c[i+1]) > 240
		}
	}
	r.set(func(s *instrument.State) {
		s.Mode, s.TimeDivS, s.Sweep, s.Running = hal.PeakDetect, 500e-6, hal.NormalSweep, true
	})
	for _, tdiv := range []float64{500e-6, 1e-3, 5e-3} {
		r.set(func(s *instrument.State) { s.TimeDivS = tdiv })
		r.after(r.seq()+3, "peak detect picture", peaks(tdiv))
	}
	if n := p.starts.Load(); n != 3 {
		t.Errorf("%d streams for three timebases", n)
	}
	st := r.Model.Snapshot()
	if why := r.get("/api/status"); strings.Contains(why, `"peak_why":"`) {
		t.Errorf("the status gives a reason against it: %.300s", why)
	}
	if st.AcqMode != 3 {
		t.Errorf("the mode is %d", st.AcqMode)
	}
	n := r.seq()
	r.Model.SetRunning(false)
	r.after(n, "stopped capture", func(f *sample.Frame) bool { return whole(f) && peaks(5e-3)(f) })
	for end := time.Now().Add(90 * time.Second); p.ends.Load() != p.starts.Load(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("stopped: %d streams of %d ended", p.ends.Load(), p.starts.Load())
		}
	}
	r.set(func(s *instrument.State) { s.TimeDivS = 100e-6 })
	r.run()
	r.after(r.seq(), "record of the SRAM", func(f *sample.Frame) bool { return f.Snapshot.TdivS == 100e-6 })
	if p.ends.Load() != p.starts.Load() {
		t.Error("a stream runs beside the SRAM's records")
	}
}

// With the spectrum open, peak detect at a timebase whose record holds every sample
// goes on recording them: the pictures are samples, and no stream of extremes runs in
// their place.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-164
func TestPeakDetectWithTheSpectrumOpen(t *testing.T) {
	m := &sram{signal: noisy}
	p := &peakFabric{sram: m}
	r := rigOn(t, p, p, peakImages{rigImages{m: m}})
	r.set(func(s *instrument.State) {
		s.Mode, s.TimeDivS, s.Sweep, s.Running = hal.PeakDetect, 100e-6, hal.NormalSweep, true
	})
	r.Model.Lease("spectrum", instrument.RecordNeed{Samples: 16384, Enough: true}, 10*time.Second)
	r.run()
	r.after(r.seq(), "picture of samples with a spectrum", func(f *sample.Frame) bool {
		r.Model.Lease("spectrum", instrument.RecordNeed{Samples: 16384, Enough: true}, 10*time.Second)
		_, ok := framecalc.Spectrum(f, 0, f.SampleS)
		return ok && f.Content == sample.RawFullRate && f.SampleS <= 2e-9
	})
	if n := p.starts.Load(); n != 0 {
		t.Errorf("%d streams started", n)
	}
}
