// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/webserver/wire"
)

// noisyPeriodNs and noiseCodes are noisy's sine period and noise.
const (
	noisyPeriodNs = 1e5
	noiseCodes    = 4.0
)

// noisy is a 10 kHz sine of 50 codes under white noise of noiseCodes.
func noisy(_ uint32, ns float64) float64 {
	return 50*math.Sin(2*math.Pi*ns/noisyPeriodNs) + noiseCodes*rand.NormFloat64()
}

// noiseOf is the root mean square, in codes, of what frame f's channel ch has
// beside its sine: the rest of the best fit of one.
func noiseOf(f *sample.Frame, ch int) float64 {
	t := &f.Traces[ch]
	at := func(i int) float64 {
		if len(t.Precision) >= f.Len() {
			return float64(t.Precision[i]) / 256
		}
		return float64(t.Codes8[i])
	}
	period := noisyPeriodNs * 1e-9 / f.SampleS
	skip := f.Cond.Guard                                                      // a filter's windows are short at the record's ends
	n := int(math.Round(math.Floor(float64(f.Len()-2*skip)/period) * period)) // whole periods: the fit's parts are independent
	var dc, s, c, rest float64
	w := 2 * math.Pi * f.SampleS / (noisyPeriodNs * 1e-9)
	for i := range n {
		v := at(skip+i) - 128
		dc += v / float64(n)
		s += 2 * v * math.Sin(w*float64(i)) / float64(n)
		c += 2 * v * math.Cos(w*float64(i)) / float64(n)
	}
	for i := range n {
		d := at(skip+i) - 128 - dc - s*math.Sin(w*float64(i)) - c*math.Cos(w*float64(i))
		rest += d * d / float64(n)
	}
	return math.Sqrt(rest)
}

// The average and the enhanced resolution take the noise off the live and the
// single record by their factor, with one channel and with two, on a short and
// on the longest record; the readings are of the record they made, and the
// status and the frame name the mode.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-010
func TestTheAcquisitionModesWork(t *testing.T) {
	r := newRecordRig(t, noisy)
	var said []string
	r.Model.OnRefused(func(err error) { said = append(said, err.Error()) })
	peak := func() float64 {
		out := string(r.SCPI.Exec([]byte("C1:PAVA? PKPK\n")))
		_, v, _ := strings.Cut(strings.TrimSpace(out), "PKPK,")
		x, err := strconv.ParseFloat(strings.TrimRight(v, "Vv"), 64)
		if err != nil {
			t.Fatalf("PKPK: %q", out)
		}
		return x
	}
	samples := 0 // of the frame noise read last
	noise := func(after uint64, what string, ok func(*sample.Frame) bool) (v float64) {
		r.after(after, what, func(f *sample.Frame) bool {
			if !ok(f) {
				return false
			}
			v, samples = noiseOf(f, 0), f.Len()
			return true
		})
		return v
	}
	// most is the noise a filter of length points may leave: its factor, and four
	// standard deviations of what so few independent values read.
	most := func(length int) float64 {
		l := float64(length)
		in := math.Hypot(noiseCodes, 1/math.Sqrt(12)) // with that of the converter's whole codes
		return in / math.Sqrt(l) * (1 + 4*math.Sqrt(l/float64(2*samples)))
	}
	mode := func() int {
		var m struct {
			Mode int `json:"acq_mode"`
		}
		if err := json.Unmarshal([]byte(r.get("/api/status")), &m); err != nil {
			t.Fatal(err)
		}
		return m.Mode
	}
	// told checks that the headers give the record shown, not the one the
	// timebase has without the mode: the LCD's from the frame, the page's from
	// its reply.
	told := func(what string) {
		var depth int
		var rate float64
		r.after(r.seq()-1, what, func(f *sample.Frame) bool {
			depth, rate = f.Depth, 1/f.StoredS()
			if f.Depth < samplesOf(f) || float64(f.Depth)*f.StoredS() < 9.5*f.Snapshot.TdivS {
				t.Errorf("%s: a record of %d samples, %g s apart, said for %d samples at %g s/div", what, f.Depth, f.StoredS(), samplesOf(f), f.Snapshot.TdivS)
			}
			return true
		})
		reply := []byte(r.get("/api/frame.bin?full=1&cols=2048"))
		var h wire.FrameHeader
		if err := json.Unmarshal(reply[8:8+binary.LittleEndian.Uint32(reply[4:])], &h); err != nil {
			t.Fatal(err)
		}
		if at := h.CaptureS * float64(max(h.AcqDecim, 1)); h.CaptureDep != depth || at > 0 && math.Abs(at*rate-1) > 1e-6 {
			t.Errorf("%s: the page's header says %d samples %g s apart, the record has %d at %g S/s", what, h.CaptureDep, at, depth, rate)
		}
	}
	for _, chans := range []int{2, 1} {
		for _, tdiv := range []float64{20e-6, 100e-6} {
			name := fmt.Sprintf("%d channels, %g s/div", chans, tdiv)
			r.set(func(s *instrument.State) {
				s.Mode, s.TimeDivS, s.DelayS, s.Channels[1].On, s.Running = hal.Normal, tdiv, 0, chans == 2, true
			})
			r.run()
			was := peak()
			r.set(func(s *instrument.State) { s.Mode, s.Averages = hal.Average, 16 })
			got := noise(r.seq()+2, name+" averaged", func(f *sample.Frame) bool { return f.Cond.Filter == "average 16/16" })
			if most := 1.15 * noiseCodes / 4; got > most {
				t.Errorf("%s: average of 16 leaves %.2f codes of noise, want %.2f at most", name, got, most)
			}
			if m := mode(); m != 1 {
				t.Errorf("%s: the status has mode %d for the average", name, m)
			}
			told(name + " averaged")
			r.Model.SetRunning(false) // an average stays shown: no other capture has to come
			r.after(r.seq()-1, "stopped average", whole)
			told(name + " averaged, stopped")
			r.run()
			// it starts over: its first picture is a single capture's
			r.after(r.seq()-1, name+" averaged again", func(f *sample.Frame) bool { return f.Cond.Filter == "average 16/16" })
			if now := peak(); now > was-.1 {
				t.Errorf("%s: the average's peak to peak reads %g V, the single captures' %g", name, now, was)
			}
			for _, length := range []int{5, 17, 63} {
				r.set(func(s *instrument.State) { s.Mode, s.EresLen = hal.HighRes, length })
				want := fmt.Sprintf("ERES %d-point", length)
				ok := func(f *sample.Frame) bool { return strings.Contains(f.Cond.Filter, want) }
				if got, bound := noise(r.seq()+2, name+" "+want, ok), most(length); got > bound {
					t.Errorf("%s: %s live leaves %.2f codes of noise, want %.2f at most", name, want, got, bound)
				}
				seq := r.seq()
				r.Model.SetSingle()
				if got, bound := noise(seq, name+" "+want+" single", func(f *sample.Frame) bool { return ok(f) && whole(f) }), most(length); got > bound {
					t.Errorf("%s: %s single leaves %.2f codes of noise, want %.2f at most", name, want, got, bound)
				}
				r.run()
			}
		}
	}
	// precision: the fabric's words at their own rate, whatever the timebase
	for _, tdiv := range []float64{20e-6, 100e-6} {
		r.set(func(s *instrument.State) {
			s.Mode, s.Precision, s.PrecisionRateHz, s.TimeDivS, s.Channels[1].On = hal.HighRes, true, 7.8125e6, tdiv, true
		})
		r.after(r.seq()+2, fmt.Sprintf("precision words at %g s/div", tdiv), func(f *sample.Frame) bool {
			return f.Snapshot.TdivS == tdiv && math.Abs(f.SampleS*7.8125e6-1) < 1e-6 && len(f.Precision(0)) == f.Len()
		})
	}
	if m := mode(); m != 4 {
		t.Errorf("the status has mode %d for precision", m)
	}
	r.set(func(s *instrument.State) { s.Precision = false })
	if m := mode(); m != 2 {
		t.Errorf("the status has mode %d for the enhanced resolution", m)
	}
	for _, name := range []string{"average", "enhanced resolution"} {
		if !slices.ContainsFunc(said, func(m string) bool {
			return strings.Contains(m, name+" of the whole record") && strings.Contains(m, "samples a screen")
		}) {
			t.Errorf("nobody said that the %s takes a coarser record: %q", name, said)
		}
	}
	// once each time a mode is switched on: two in each of four rounds, and the
	// enhanced resolution once more after the precision, if the engine has got to it
	if len(said) > 9 {
		t.Errorf("said %d times: %q", len(said), said)
	}
}

// A clean step stays between its levels in every mode, live and stopped, at the
// timebases whose records are decimated too: what overshoots there would be
// taken for ringing in the circuit. The head's bandwidth is what the record was
// left with.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-010
func TestTheAcquisitionModesDoNotOvershoot(t *testing.T) {
	const half = 50.0
	r := newRecordRig(t, func(_ uint32, ns float64) float64 { return math.Copysign(half, math.Sin(2*math.Pi*ns/1e6)) })
	for _, tdiv := range []float64{20e-6, 100e-6, 500e-6, 2e-3} {
		for _, m := range []struct {
			set  func(*instrument.State)
			done string // what the record's conditions name
			stop bool
		}{
			{func(s *instrument.State) { s.Mode, s.Averages = hal.Average, 4 }, "average 4/4", false},
			{func(s *instrument.State) { s.Mode, s.EresLen = hal.HighRes, 3 }, "ERES 3-point", false},
			{func(s *instrument.State) { s.Mode, s.EresLen = hal.HighRes, 63 }, "ERES 63-point", false},
			{func(s *instrument.State) { s.Mode, s.EresLen = hal.HighRes, 3 }, "ERES 3-point", true},
			{func(s *instrument.State) { s.Mode, s.Precision, s.PrecisionRateHz = hal.HighRes, true, 7.8125e6 }, "", false},
			{func(s *instrument.State) { s.Mode, s.Precision, s.PrecisionRateHz = hal.HighRes, true, 7.8125e6 }, "CIC3", true},
			{func(s *instrument.State) { s.Mode = hal.Normal }, "", true},
		} {
			r.set(func(s *instrument.State) {
				s.TimeDivS, s.DelayS, s.Channels[1].On, s.Precision, s.Running = tdiv, 0, true, false, true
				m.set(s)
			})
			after := r.seq() + 2
			if m.stop {
				r.run()
				r.stop()
				after = r.seq() - 1
			}
			what := fmt.Sprintf("%q at %g s/div, stopped %v", m.done, tdiv, m.stop)
			r.after(after, what, func(f *sample.Frame) bool {
				if f.Snapshot.TdivS != tdiv || !strings.Contains(f.Cond.Filter, m.done) || m.stop && !whole(f) {
					return false
				}
				codes := f.Codes8(0)[:f.Len()]
				lo, hi := float64(slices.Min(codes))-128, float64(slices.Max(codes))-128
				if q := f.Precision(0); len(q) >= f.Len() {
					lo, hi = float64(slices.Min(q[:f.Len()]))/256-128, float64(slices.Max(q[:f.Len()]))/256-128
				}
				if hi > half+1 || lo < -half-1 {
					t.Errorf("%s: a step between %g and %g codes comes out from %.2f to %.2f", what, -half, half, lo, hi)
				}
				if f.AcqDecim > 1 && f.Content != sample.PeakPairs && (f.Cond.BandwidthHz <= 0 || f.Cond.BandwidthHz > .5/f.SampleS) {
					t.Errorf("%s: a bandwidth of %g Hz left at %g S/s", what, f.Cond.BandwidthHz, 1/f.SampleS)
				}
				return true
			})
		}
	}
}

// ERes chosen right after Default Setup filters: it has a length that does, and
// the row offers none that does not.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-010
func TestEnhancedResolutionWorksAfterDefaultSetup(t *testing.T) {
	r := newRecordRig(t, noisy)
	n := r.seq()
	r.post("/api/panel", `{"button":"defaultsetup"}`)
	r.after(n+2, "frame after Default Setup", func(f *sample.Frame) bool { return !strings.Contains(f.Cond.Filter, "ERES") })
	n = r.seq()
	r.post("/api/panel", `{"set":{"row":"acq.mode","text":"ERes"}}`)
	r.after(n, "frame filtered by the default length", func(f *sample.Frame) bool { return strings.Contains(f.Cond.Filter, "ERES 15-point") })
}
