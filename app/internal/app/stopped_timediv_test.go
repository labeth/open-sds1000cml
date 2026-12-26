// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"math"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// traceEdges are the plot columns in which CH1 of the picture p crosses its
// middle, first and last are the first and the last column it is in at all.
func traceEdges(t *testing.T, p string) (edges []int, first, last int) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader([]byte(p)))
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	first, last = -1, -1
	top, bottom := b.Max.Y, 0
	for x := b.Min.X + 60; x < b.Max.X-60; x++ {
		for y := b.Min.Y + 60; y < b.Max.Y-120; y++ {
			if isC1(img, x, y) {
				top, bottom, last = min(top, y), max(bottom, y), x
				if first < 0 {
					first = x
				}
			}
		}
	}
	was := -9
	for x := max(first, 0); x <= last; x++ {
		if isC1(img, x, (top+bottom)/2) {
			if x > was+3 {
				edges = append(edges, x)
			}
			was = x
		}
	}
	return edges, first, last
}

// isC1 reports CH1's yellow.
func isC1(img image.Image, x, y int) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	return r > 0xB000 && g > 0x9000 && b < 0x7000
}

// A time/div turned on a stopped record zooms the record: the picture has the
// signal's period where the axis says, in every mode. The axis alone changed,
// and 1 kHz stopped at 200 us/div filled 5 ms with two periods. A STOP that comes
// with another time/div shows the record at that one.
// TRLC-LINKS: REQ-SDS-010
func TestATimeDivOnAStoppedRecordZoomsIt(t *testing.T) {
	r := newRecordRig(t, func(_ uint32, ns float64) float64 { return math.Copysign(50, math.Sin(2*math.Pi*ns/1e6)) })
	r.set(func(s *instrument.State) { s.Channels[1].On = false })
	shows := func(what string, tdiv float64) {
		t.Helper()
		want := 720 * .5e-3 / (10 * tdiv) // columns between two edges, of a plot about 720 wide
		var edges []int
		first, last, why := 0, 0, ""
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			edges, first, last = traceEdges(t, r.get("/api/screen.png"))
			why = ""
			for i := range edges[min(len(edges), 1):] {
				if d := float64(edges[i+1] - edges[i]); math.Abs(d-want) > .12*want+2 {
					why = fmt.Sprintf("edges %g columns apart, want about %.0f", d, want)
				}
			}
			if most := 680/want + 1; len(edges) == 0 || float64(len(edges)) > most+1 {
				why = fmt.Sprintf("%d edges, want 1 to %.1f", len(edges), most)
			}
			if why == "" {
				break
			}
		}
		t.Logf("%s: edges %v, trace %d..%d", what, edges, first, last)
		if why != "" {
			t.Errorf("%s: %s", what, why)
		}
	}
	for _, m := range []struct {
		name string
		mode hal.AcqMode
	}{{"normal", hal.Normal}, {"peak detect", hal.PeakDetect}, {"average", hal.Average}, {"enhanced resolution", hal.HighRes}} {
		for _, td := range [][2]float64{{200e-6, 500e-6}, {500e-6, 200e-6}, {200e-6, 50e-6}, {1e-3, 100e-6}} {
			name := fmt.Sprintf("%s, %g to %g us/div", m.name, td[0]*1e6, td[1]*1e6)
			n := r.seq()
			r.set(func(s *instrument.State) {
				s.Mode, s.TimeDivS, s.Running = m.mode, td[0], true
				if m.mode == hal.HighRes {
					s.EresLen = 16
				}
			})
			r.after(n, name, func(f *sample.Frame) bool { return f.Snapshot.TdivS == td[0] && f.Seq > n+2 })
			r.Model.SetRunning(false)
			shows(name+", stopped", td[0])
			r.set(func(s *instrument.State) { s.TimeDivS = td[1] })
			shows(name, td[1])
			r.set(func(s *instrument.State) { s.TimeDivS = td[0] })
			shows(name+" and back", td[0])

			n = r.seq()
			r.Model.SetRunning(true)
			r.after(n+2, name, func(*sample.Frame) bool { return true })
			r.set(func(s *instrument.State) { s.Running, s.TimeDivS = false, td[1] })
			shows(name+" with the stop", td[1])
		}
	}
}
