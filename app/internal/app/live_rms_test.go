// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/webserver/wire"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
)

// hashNoise is noise of standard deviation 1 that depends on the time alone:
// every capture is the same, so that three surfaces that read three frames
// read one signal.
// TRLC-LINKS: REQ-SDS-164
func hashNoise(ns float64) float64 {
	x, sum := uint64(int64(math.Round(ns*4)))*0x9e3779b97f4a7c15, 0.0
	for range 4 {
		x ^= x >> 30
		x *= 0xbf58476d1ce4e5b9
		x ^= x >> 27
		x *= 0x94d049bb133111eb
		sum += float64(x>>11) / (1 << 53)
	}
	return (sum - 2) * math.Sqrt(3)
}

// readings are a surface's mean, RMS and AC RMS in volts; NaN: no reading.
type readings [3]float64

// surfaces are C1's readings on the page, over SCPI (which has no AC RMS) and
// on the LCD.
// TRLC-LINKS: REQ-SDS-024, REQ-SDS-164
func (r *recordRig) surfaces() (page, scpi, lcd readings, vpc float64) {
	r.t.Helper()
	f, err := wire.DecodeFrame(ask(r.t, http.MethodGet, r.url+"/api/frame.bin?since=0&cols=2048&full=1&meas=1", ""))
	if err != nil || len(f.Traces) == 0 || f.Traces[0].Meas == nil {
		r.t.Fatalf("the page's reply: %v, %+v", err, f.Header)
	}
	m := f.Traces[0].Meas
	page = readings{m.Vmean, m.Vrms, m.VrmsAC}
	for i, id := range []string{"mean", "rms", "acrms"} {
		if m.Unknown(id) {
			page[i] = math.NaN()
		}
	}
	scpi[2] = math.NaN()
	for i, name := range []string{"MEAN", "RMS"} {
		reply := strings.TrimSpace(string(r.c.scpi.HandleLine([]byte("C1:PAVA? " + name + "\n"))))
		scpi[i] = volts(r.t, reply[strings.LastIndex(reply, ",")+1:])
	}
	r.Frames.WithFrame(func(f *sample.Frame) {
		if f != nil {
			r.UI.OnFrame(sample.View8Frame(f)) // as the display's loop does, which a rig has none of
		}
	})
	_, v := r.UI.Snapshot()
	if v.Meas == nil {
		r.t.Fatal("no MEASURE pane")
	}
	for _, row := range v.Meas.AllRows {
		for i, name := range []string{"Vmean", "Vrms", "ACrms"} {
			if row[0] == name {
				lcd[i] = volts(r.t, row[1])
			}
		}
	}
	return page, scpi, lcd, math.Abs(f.Traces[0].Scale.PerCodeV) * f.Traces[0].Scale.CodesPerDiv / acq.CodesPerDiv
}

// volts is a reading as a surface writes it.
// TRLC-LINKS: REQ-SDS-164
func volts(t *testing.T, s string) float64 {
	t.Helper()
	s = strings.TrimSuffix(strings.TrimSpace(s), "V")
	if s == "" || strings.HasPrefix(s, "*") || s == "—" {
		return math.NaN()
	}
	by := 1.0
	for unit, x := range map[string]float64{"m": 1e-3, "µ": 1e-6, "u": 1e-6} {
		if rest, ok := strings.CutSuffix(s, unit); ok {
			s, by = rest, x
		}
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), "\u2212", "-"), 64)
	if err != nil {
		t.Fatalf("reading %q: %v", s, err)
	}
	return v * by
}

// The mean and the RMS of a running scope are those of its record's samples on
// the page, over SCPI and on the LCD alike, whether the record is read whole, as
// an envelope or as an envelope of a decimated one; and those of the same signal
// stopped. (Seen on the scope: a flat line of 2.07 mV RMS read 4.28 mV running.)
// TRLC-LINKS: REQ-SDS-024, REQ-SDS-164
func TestTheRunningRMSIsTheStoppedOne(t *testing.T) {
	type signal struct {
		name string
		at   func(ns, tdiv float64) float64
		want [3]float64 // codes; 0: what the stopped record says
	}
	signals := []signal{
		{"flat noise", func(ns, _ float64) float64 { return 3 + .488*hashNoise(ns) }, [3]float64{3, 0, 0}},
		{"noise", func(ns, _ float64) float64 { return 6 * hashNoise(ns) }, [3]float64{}},
		{"sine", func(ns, tdiv float64) float64 { return 60 * math.Sin(2*math.Pi*ns/(.37e9*tdiv)) }, [3]float64{0, 42.43, 42.43}},
		{"square, a fifth high", func(ns, tdiv float64) float64 {
			if x := ns / (.37e9 * tdiv); x-math.Floor(x) < .2 {
				return 80
			}
			return 0
		}, [3]float64{16, 35.78, 32}},
		{"offset and ripple", func(ns, tdiv float64) float64 {
			return 50 + 5*math.Sin(2*math.Pi*ns/(.013e9*tdiv)) + .4*hashNoise(ns)
		}, [3]float64{50, 50.1, 0}},
	}
	type source struct {
		signal
		tdiv float64
	}
	var now atomic.Pointer[source]
	now.Store(&source{signals[0], 1e-6})
	r := newRecordRigOn(t, &sram{every: true, signal: func(_ uint32, ns float64) float64 {
		s := now.Load()
		return s.at(ns, s.tdiv)
	}})
	if a := r.UI.RemoteWorkspace("measure"); !a.OK {
		t.Fatal(a.Error)
	}
	v := r.UI.SettingsView()
	v.UI.MeasAll = true
	r.UI.ApplySettingsView(v)
	envelopes := 0
	for _, tdiv := range []float64{500e-9, 10e-6, 100e-6, 5e-3} {
		for _, s := range signals {
			now.Store(&source{s, tdiv})
			n := r.seq()
			r.set(func(st *instrument.State) { st.Running, st.TimeDivS = true, tdiv })
			r.after(n+2, "live picture", func(f *sample.Frame) bool {
				r.Model.LeaseMoments(3 * time.Second) // as a display that shows them: they are read for no one else
				ok := f.Snapshot.TdivS == tdiv && (f.Content != sample.PeakPairs || f.Traces[0].Moments.Read != 0)
				if ok && f.Content == sample.PeakPairs {
					envelopes++
				}
				return ok
			})
			var page, scpi, lcd readings
			var vpc float64
			for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				page, scpi, lcd, vpc = r.surfaces()
				if near(page, scpi, 2, .03*page[1]+.3*vpc) && near(page, lcd, 3, .03*page[1]+.3*vpc) {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("%s at %g s/div: the page reads %v, SCPI %v, the LCD %v", s.name, tdiv, page, scpi, lcd)
				}
			}
			// Of a long record one read takes four short stretches, and is off by
			// where they fall: the reads one after the other are right on average.
			if tdiv > 10e-6 {
				const reads = 10
				for range reads - 1 {
					time.Sleep(engine.EdgeDetailEvery)
					more, _, _, _ := r.surfaces()
					for i := range page {
						page[i] += more[i]
					}
				}
				for i := range page {
					page[i] /= reads
				}
			}
			n = r.seq()
			r.set(func(st *instrument.State) { st.Running = false })
			r.after(n, "stopped record", func(f *sample.Frame) bool { return f.Lasting })
			still, _, _, _ := r.surfaces()
			what := fmt.Sprintf("%s at %g s/div", s.name, tdiv)
			for i, id := range []string{"mean", "RMS", "AC RMS"} {
				if math.Abs(page[i]-still[i]) > max(.05*still[1], .25*vpc) || i == 2 && math.Abs(page[i]-still[i]) > max(.1*still[i], .1*vpc) {
					t.Errorf("%s: %s %.4g codes running, %.4g stopped", what, id, page[i]/vpc, still[i]/vpc)
				}
				if want := s.want[i]; want != 0 && math.Abs(page[i]/vpc-want) > max(.05*want, .5) {
					t.Errorf("%s: %s %.4g codes, want %.4g", what, id, page[i]/vpc, want)
				}
			}
		}
	}
	if envelopes < 10 {
		t.Errorf("only %d of the live pictures were envelopes", envelopes)
	}
}

// near reports the first n of a and b within tol of one another, all read.
// TRLC-LINKS: REQ-SDS-164
func near(a, b readings, n int, tol float64) bool {
	for i := range n {
		if !(math.Abs(a[i]-b[i]) <= tol) {
			return false
		}
	}
	return true
}

// A running triangle has its whole swing for amplitude, half its period high and
// no overshoot, on the page, over SCPI and on the LCD: its samples as its
// envelope. (It read half its amplitude and a duty of 73 %.)
// TRLC-LINKS: REQ-SDS-024, REQ-SDS-164
func TestARunningTriangleMeasuresAlikeEverywhere(t *testing.T) {
	var now atomic.Pointer[float64]
	first := 500e-9
	now.Store(&first)
	r := newRecordRigOn(t, &sram{every: true, signal: func(_ uint32, ns float64) float64 {
		x := ns / (3.7e9 * *now.Load())
		return 60 - 240*math.Abs(x-math.Floor(x)-.5) // -60 to 60 codes
	}})
	if a := r.UI.RemoteWorkspace("measure"); !a.OK {
		t.Fatal(a.Error)
	}
	v := r.UI.SettingsView()
	v.UI.MeasAll = true
	r.UI.ApplySettingsView(v)
	for _, tdiv := range []float64{500e-9, 100e-6} {
		now.Store(&tdiv)
		n := r.seq()
		r.set(func(st *instrument.State) { st.Running, st.TimeDivS = true, tdiv })
		r.after(n+2, "live picture", func(f *sample.Frame) bool { return f.Snapshot.TdivS == tdiv })
		_, _, _, vpc := r.surfaces()
		f, err := wire.DecodeFrame(ask(t, http.MethodGet, r.url+"/api/frame.bin?since=0&cols=2048&full=1&meas=1", ""))
		if err != nil {
			t.Fatal(err)
		}
		m := f.Traces[0].Meas
		page := map[string]float64{"AMPL": m.Vampl, "DUTY": m.Duty, "RISE": m.RiseS}
		for name, want := range map[string]float64{"AMPL": 120 * vpc, "DUTY": 50, "RISE": .4 * 3.7 * tdiv} {
			reply := strings.TrimSpace(string(r.c.scpi.HandleLine([]byte("C1:PAVA? " + name + "\n"))))
			got, err := strconv.ParseFloat(strings.TrimRight(reply[strings.LastIndex(reply, ",")+1:], "Vs%"), 64)
			if err != nil || math.Abs(got-want) > .03*want || math.Abs(page[name]-want) > .03*want {
				t.Errorf("%g s/div: %s is %q, on the page %.4g, want %.4g", tdiv, name, reply, page[name], want)
			}
		}
		if reply := string(r.c.scpi.HandleLine([]byte("C1:PAVA? OVSP\n"))); !strings.Contains(reply, "****") || !m.ShootUnknown {
			t.Errorf("%g s/div: overshoot %q, on the page unknown: %v", tdiv, reply, m.ShootUnknown)
		}
		_, ui := r.UI.Snapshot()
		seen := 0
		for _, row := range ui.Meas.AllRows {
			switch row[0] {
			case "Vampl":
				seen++
				if got := volts(t, row[1]); math.Abs(got-120*vpc) > .03*120*vpc {
					t.Errorf("%g s/div: amplitude %q on the LCD", tdiv, row[1])
				}
			case "Duty":
				seen++
				if got, err := strconv.ParseFloat(strings.TrimRight(row[1], " %"), 64); err != nil || math.Abs(got-50) > 1.5 {
					t.Errorf("%g s/div: duty %q on the LCD", tdiv, row[1])
				}
			case "Overshoot":
				seen++
				if row[1] != "—" {
					t.Errorf("%g s/div: overshoot %q on the LCD", tdiv, row[1])
				}
			}
		}
		if seen != 3 {
			t.Errorf("%d of the three rows on the LCD: %v", seen, ui.Meas.AllRows)
		}
	}
}

// A page zoomed into a live picture has its stretch at full detail in every
// frame it is given, and the scope reads it for few of the others.
// TRLC-LINKS: REQ-SDS-164
func TestTheZoomedPageGetsItsStretch(t *testing.T) {
	r := newRecordRigOn(t, &sram{every: true, signal: func(_ uint32, ns float64) float64 { return 60 * math.Sin(2*math.Pi*ns/37e3) }})
	n := r.seq()
	r.set(func(st *instrument.State) { st.Running, st.TimeDivS = true, 100e-6 })
	r.after(n+2, "live picture", func(f *sample.Frame) bool { return f.Content == sample.PeakPairs })
	since, first := uint64(0), uint64(0)
	const pages = 12
	for range pages {
		f, err := wire.DecodeFrame(ask(t, http.MethodGet, r.url+"/api/frame.bin?since="+strconv.FormatUint(since, 10)+"&cols=1000&full=1&waitms=2000&view=-0.1,0.1,1000", ""))
		if err != nil || f.Header.Unchanged || f.Header.ViewN < 2 {
			t.Fatalf("after frame %d: %v, %+v", since, err, f.Header)
		}
		if since = f.Header.Seq; first == 0 {
			first = since
		}
	}
	if since < first+pages-1 {
		t.Errorf("%d replies from frame %d to %d", pages, first, since)
	}
}

// The mean and the RMS of a live picture are read for a surface that shows one:
// MEASURE's all values and a mean chosen, not its Vpp and Freq, and no other
// workspace; the page's request that says so; a question over SCPI, whose first
// answer has it.
// TRLC-LINKS: REQ-SDS-024, REQ-SDS-164
func TestAMeanIsReadForWhoShowsIt(t *testing.T) {
	r := newRecordRigOn(t, &sram{every: true, signal: func(_ uint32, ns float64) float64 { return 60 * math.Sin(2*math.Pi*ns/37e3) }})
	n := r.seq()
	r.set(func(st *instrument.State) { st.Running, st.TimeDivS = true, 100e-6 })
	r.after(n+2, "live picture", func(f *sample.Frame) bool { return f.Content == sample.PeakPairs })
	show := func(ws string, all bool) {
		t.Helper()
		if a := r.UI.RemoteWorkspace(ws); !a.OK {
			t.Fatal(a.Error)
		}
		v := r.UI.SettingsView()
		v.UI.MeasAll = all
		r.UI.ApplySettingsView(v)
		r.UI.HUD(2)
	}
	page := func(more string) { ask(t, http.MethodGet, r.url+"/api/frame.bin?since=0&cols=1000&full=1"+more, "") }
	show("measure", false)
	show("scope", true)
	page("")
	r.c.scpi.HandleLine([]byte("C1:PAVA? PKPK\n"))
	if r.Model.MomentsLeased() {
		t.Fatal("a mean is read that nobody shows")
	}
	if reply := string(r.c.scpi.HandleLine([]byte("C1:PAVA? RMS\n"))); strings.Contains(reply, "****") {
		t.Errorf("the first question for the RMS: %q", reply)
	}
	for name, ask := range map[string]func(){"the display": func() { show("measure", true) }, "the page": func() { page("&meas=1") }} {
		for end := time.Now().Add(30 * time.Second); r.Model.MomentsLeased(); time.Sleep(20 * time.Millisecond) {
			show("scope", true)
			if time.Now().After(end) {
				t.Fatal("the reads go on")
			}
		}
		if ask(); !r.Model.MomentsLeased() {
			t.Errorf("%s shows a mean and none is read", name)
		}
	}
}
