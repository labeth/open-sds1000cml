// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package board_test

import (
	"errors"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
)

type refusingSPI struct{ bad bool }

func (s *refusingSPI) err() error {
	if s.bad {
		return errors.New("spidev: input/output error")
	}
	return nil
}
func (s *refusingSPI) WriteRelay(uint32) error      { return s.err() }
func (s *refusingSPI) WriteGain(uint8, uint8) error { return s.err() }

// refusedArms arms n captures, a housekeeping pass before each, and is how many
// were refused.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-015
func refusedArms(b *acq.Board, n int) (refused int) {
	for range n {
		b.Platform().Service()
		if err := b.Acquirer().Arm(); err != nil {
			refused++
			continue
		}
		_ = b.Acquirer().Stop()
	}
	return refused
}

// A front end that refuses its writes from now on costs a few captures; then the
// scope goes on at the scale the hardware has and says so once, and a setting is
// tried again when it is made. Once it answers, it is as before.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-015
func TestCapturesGoOnWithARefusingFrontEnd(t *testing.T) {
	s := &refusingSPI{}
	b := acq.New(acq.Config{Memory: &fabric{}, Panel: plane{}})
	fe := analog.New(s, func(time.Duration) {}, nil)
	b.SetFrontEnd(fe)
	b.ProbeImage(t.Logf)
	if _, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 1e-3, PretrigFrac: .5}); err != nil {
		t.Fatal(err)
	}
	set := func(v float64) {
		t.Helper()
		c := b.FrontEnd().Get(0)
		c.On, c.VoltsDiv = true, v
		if _, err := b.FrontEnd().Set(0, c); err != nil {
			t.Fatal(err)
		}
	}
	faults, ok := b.Acquirer().(hal.FaultNoter)
	if !ok {
		t.Fatal("the board tells of no fault")
	}
	is := func(when string, refused, most int, v float64, told bool) {
		t.Helper()
		if refused > most || fe.Get(0).VoltsDiv != v || fe.Pending() {
			t.Errorf("%s: %d arms refused, want %d at most; %g V/div, want %g; pending %v", when, refused, most, fe.Get(0).VoltsDiv, v, fe.Pending())
		}
		if err := faults.TakeFault(); (err != nil) != told {
			t.Errorf("%s: told %v, want one: %v", when, err, told)
		}
	}
	set(.5)
	is("the front end answers", refusedArms(b, 3), 0, .5, false)
	s.bad = true
	set(.1)
	is("it answers no more", refusedArms(b, 200), 3, .5, true)
	is("later", refusedArms(b, 200), 0, .5, false)
	set(.2)
	is("another setting", refusedArms(b, 200), 1, .5, true)
	s.bad = false
	set(.2)
	is("it answers again", refusedArms(b, 3), 0, .2, false)
}
