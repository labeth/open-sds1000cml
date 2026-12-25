// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"math"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// A trigger position at the edge of the screen or off it, left or right, with a slow signal: the
// captures count and a SINGLE ends; at a position on the screen, its edges
// included, the live picture is of the time the delay says.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-011
func TestATriggerOffTheScreen(t *testing.T) {
	const ms = 1e6 // ns
	slow := func(_ uint32, ns float64) float64 { return 40 * math.Sin(2*math.Pi*ns/ms) }
	r := newRecordRig(t, slow)
	for _, tdiv := range []float64{20e-6, 100e-6} {
		for _, screens := range []float64{-2, -1, -.6, -.5, -.49, -.4, 0, .4, .49, .5, .6, 1, 2} {
			delay := screens * 10 * tdiv
			name := fmt.Sprintf("%g s/div, screen centre %g s after the trigger", tdiv, delay)
			n := r.seq()
			r.set(func(s *instrument.State) {
				s.Running, s.TimeDivS, s.DelayS, s.Sweep = true, tdiv, delay, hal.NormalSweep
				s.Trigger.Active().Stages[0].Levels.High = 0
			})
			before := r.Model.Snapshot()
			var got, want float64
			var held bool
			r.after(n+3, "live picture at "+name, func(f *sample.Frame) bool {
				if f.Snapshot.TdivS != tdiv {
					return false
				}
				// the screen's middle: with the trigger in the frame counted from
				// it, else the frame's own middle
				mid := float64(f.Len()) / 2
				if f.TriggerAt >= 0 {
					mid = f.TriggerAt + delay/f.SampleS
				}
				if held = mid >= 1 && mid < float64(f.Len()-1); held {
					got = float64(f.Codes8(0)[int(mid)]) - 128
					want = slow(0, delay*1e9)
				}
				return true
			})
			// a position off the screen is no control's; the picture of one is as
			// near as the record goes
			if math.Abs(screens) <= .5 && (!held || math.Abs(got-want) > 6) {
				t.Errorf("%s: the middle of the picture is %.0f codes (held: %v), the signal there is %.0f", name, got, held, want)
			}
			n = r.seq()
			r.Model.SetSingle()
			r.after(n, "single at "+name, func(*sample.Frame) bool { return !r.Model.State().Running })
			after := r.Model.Snapshot()
			if bad := after.FalseTriggers - before.FalseTriggers; bad > 0 {
				t.Errorf("%s: %d of %d captures were rejected", name, bad, after.Frames-before.Frames)
			}
		}
	}
}
