// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
)

// A click that lands while the engine commits the state before it stays:
// neither the settings the engine took before the click nor the ones the
// board staged are written over it, and the next click steps from it.
// TRLC-LINKS: REQ-SDS-015, REQ-SDS-095
func TestAnOlderCommitNeverUndoesAKnob(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first bool // the click lands before the board stages, else after
		want  float64
	}{{"before staging", true, 0.2}, {"after staging", false, 0.5}} {
		t.Run(tc.name, func(t *testing.T) {
			r := modelRig(t)
			b := r.board
			if err := r.afe.SetVdivV(0, 1); err != nil {
				t.Fatal(err)
			}
			r.levels.SetOffset(0, 0)
			b.Platform().Service()
			click := func() {
				r.pc.Input(hal.InputEvent{Source: hal.FromPanel, Kind: hal.KnobEvent, Knob: "ch1vdiv", Steps: 1})
				r.pc.Input(hal.InputEvent{Source: hal.FromPanel, Kind: hal.KnobEvent, Knob: "ch1pos", Steps: 1})
			}
			click()
			old, _ := r.m.Wanted() // the engine takes the first click's state
			if tc.first {
				click()
			} else { // the front end behind the model: this state is still to apply
				_ = r.afe.FrontEnd.SetVdivV(0, 1)
			}
			if _, err := b.FrontEnd().Set(0, old.Channels[0]); err != nil {
				t.Fatal(err)
			}
			if !tc.first {
				click()
			}
			b.Platform().Service()
			want, _ := r.m.Wanted()
			if v := r.afe.VdivV(0); v != tc.want || want.Channels[0].VoltsDiv != tc.want {
				t.Errorf("clicks from 1 V/div: front end %g, model %g; want %g in both", v, want.Channels[0].VoltsDiv, tc.want)
			}
			if o := r.afe.OffsetReqV(0); o != want.Channels[0].OffsetV || o == 0 {
				t.Errorf("one position step: front end %g V, model %g V", o, want.Channels[0].OffsetV)
			}
		})
	}
}

// Clicks both ways while the engine commits without a pause: each one
// moves the V/div one step, the first after a reversal too.
// TRLC-LINKS: REQ-SDS-015
func TestKnobReversalsWhileTheEngineCommits(t *testing.T) {
	r := modelRig(t)
	if err := r.afe.SetVdivV(0, 0.1); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			s, gen := r.m.Wanted()
			time.Sleep(500 * time.Microsecond) // the capture's halt
			for ch := range s.Channels {
				got, err := r.board.FrontEnd().Set(ch, s.Channels[ch])
				if err != nil {
					t.Error(err)
					return
				}
				s.Channels[ch] = got
			}
			time.Sleep(2 * time.Millisecond) // plan and trigger
			r.m.Applied(s, gen)
			r.board.Platform().Service()
		}
	}()
	ladder := r.afe.Ladder(0)
	at := func() int {
		for i, s := range ladder {
			if s.VoltsDiv == r.afe.VdivV(0) {
				return i
			}
		}
		return -1
	}
	pos, lost := at(), 0
	for i := range 200 {
		n := []int{1, 1, 1, -1, -1, -1, 2, -2}[i%8]
		r.pc.Input(hal.InputEvent{Source: hal.FromPanel, Kind: hal.KnobEvent, Knob: "ch1vdiv", Steps: n})
		time.Sleep(1500 * time.Microsecond)
		pos -= n
		if got := at(); got != pos {
			lost++
			pos = got
		}
	}
	close(stop)
	<-done
	if lost > 0 {
		t.Errorf("%d of 200 turns did not end where they were turned to", lost)
	}
}
