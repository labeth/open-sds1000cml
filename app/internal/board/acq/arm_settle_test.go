// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// orderLog is the memory, the front end and the panel plane writing one log.
type orderLog struct {
	*fakeMem
	hal.FrontEnd
	b   *Board
	ch  hal.Channel
	due bool
	log []string
}

func (o *orderLog) Arm(ctx context.Context, c sramcapture.Config) error {
	o.log = append(o.log, "arm")
	return o.fakeMem.Arm(ctx, c)
}

func (o *orderLog) Get(int) hal.Channel                               { return o.ch }
func (o *orderLog) Preview(_ int, c hal.Channel) (hal.Channel, error) { return c, nil }
func (o *orderLog) Pending() bool                                     { return o.due }

func (o *orderLog) Set(_ int, c hal.Channel) (hal.Channel, error) {
	o.ch, o.due = c, true
	return c, nil
}

// Flush writes the range and stages the offset's DAC, as the board's does.
func (o *orderLog) Flush() (bool, error) {
	if !o.due {
		return false, nil
	}
	o.due = false
	o.log = append(o.log, "range")
	o.b.StageOffsetDAC(0, 9000)
	return true, nil
}

// orderPanel is orderLog's panel plane.
type orderPanel struct {
	cs3Log
	o *orderLog
}

func (p *orderPanel) Write(_ uint8, sel, _ uint16) error {
	switch sel {
	case cs3OffC1Hi:
		p.o.log = append(p.o.log, "offset")
	case cs3LevelBHi:
		p.o.log = append(p.o.log, "level")
	}
	return nil
}

// settleRig is a board on a clock of its own whose waits are in the log.
func settleRig() (o *orderLog, b *Board, now *time.Time) {
	o = &orderLog{fakeMem: &fakeMem{freezeAt: 3, caps: map[string]bool{}}, ch: hal.Channel{On: true, VoltsDiv: 1, Probe: 1}}
	b = New(Config{Memory: o, Panel: &orderPanel{o: o}})
	o.b = b
	b.SetFrontEnd(o)
	b.ProbeImage(func(string, ...any) {})
	at := time.Unix(1000, 0)
	b.SetLog(nil, func() time.Time { return at })
	b.SetSleep(func(d time.Duration) {
		at = at.Add(d)
		o.log = append(o.log, "settle "+d.String())
	})
	return o, b, &at
}

// A V/div, offset or level change is on the DACs before the capture it is for
// starts. A capture that is kept (ArmSettled) starts once they have settled; an
// arm with nothing changed waits for nothing. (The offset and level went out at
// the owner's next turn, after the arm: the trace stepped inside the first
// record.)
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-015
func TestTheFrontEndSettlesBeforeTheArm(t *testing.T) {
	o, b, now := settleRig()
	step := func(name string, want ...string) {
		t.Helper()
		o.log = nil
		a, ok := b.Acquirer().(hal.SettledArmer)
		if !ok {
			t.Fatal("the board offers no settled arm")
		}
		if err := a.ArmSettled(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(o.log, want) {
			t.Errorf("%s: %v, want %v", name, o.log, want)
		}
	}
	step("nothing changed", "arm")
	c := o.ch
	c.VoltsDiv = .1
	if _, err := b.FrontEnd().Set(0, c); err != nil {
		t.Fatal(err)
	}
	step("a new V/div", "range", "offset", "settle 50ms", "arm")
	step("the next arm", "arm")
	b.StageOffsetDAC(0, 9100)
	step("a new offset", "offset", "settle 50ms", "arm")
	b.StageLevelDAC(31000)
	step("a new level", "level", "settle 2ms", "arm")

	// Written by the owner's own turn just before: what is left is waited.
	b.StageOffsetDAC(0, 9200)
	b.Platform().Service()
	*now = now.Add(35 * time.Millisecond)
	step("half settled", "settle 15ms", "arm")
	b.StageOffsetDAC(0, 9250)
	b.Platform().Service()
	*now = now.Add(10 * time.Millisecond)
	b.StageLevelDAC(31100)
	step("a level after an offset", "level", "settle 40ms", "arm")
	b.StageOffsetDAC(0, 9300)
	b.Platform().Service()
	*now = now.Add(time.Second)
	step("settled long ago", "arm")
}

// A capture of a running scope does not wait for the front end: it is armed 2 ms
// after the write, as fast as a knob turns, and says that it holds the settling
// when its first sample is of it.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-015
func TestACaptureWhileTheFrontEndSettlesSaysSo(t *testing.T) {
	o, b, now := settleRig()
	capture := func(name string, wait, unsettled bool, during func()) {
		t.Helper()
		o.log = nil
		if err := b.Acquirer().Arm(); err != nil {
			t.Fatal(err)
		}
		if waits := slices.Contains(o.log, "settle 2ms"); waits != wait || slices.Contains(o.log, "settle 50ms") {
			t.Errorf("%s: %v, want a wait of 2 ms: %v", name, o.log, wait)
		}
		o.polls = 0
		if _, err := b.Acquirer().Wait(t.Context(), 0); !errors.Is(err, hal.ErrTimeout) { // a look with no trigger
			t.Fatal(err)
		}
		if during != nil {
			during()
		}
		st, err := b.Acquirer().Wait(t.Context(), time.Second)
		if err != nil || st.Unsettled != unsettled {
			t.Errorf("%s: %+v (%v), want unsettled %v", name, st, err, unsettled)
		}
	}
	capture("at rest", false, false, nil)
	for i := range 5 { // 20 detents a second: every capture is drawn at once
		b.StageOffsetDAC(0, uint16(9000+i))
		capture("an offset", true, true, nil)
		*now = now.Add(30 * time.Millisecond)
	}
	capture("30 ms after it", false, true, nil)
	*now = now.Add(20 * time.Millisecond)
	capture("50 ms after it", false, false, nil)
	b.StageLevelDAC(31000)
	capture("a level", true, false, nil)
	capture("an offset written while it waits", false, true, func() {
		b.StageOffsetDAC(0, 9300)
		b.Platform().Service()
	})
	*now = now.Add(20 * time.Millisecond)
	capture("a trigger that came late", false, false, func() { // the record is of the time around it
		*now = now.Add(time.Second)
		o.polls = 0
		if _, err := b.Acquirer().Wait(t.Context(), 0); !errors.Is(err, hal.ErrTimeout) {
			t.Fatal(err)
		}
	})
}

// A running acquisition arms again with nothing changed: it waits for nothing
// and writes nothing, only the capture's own arm.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-015
func TestAPlainReArmWaitsForNothing(t *testing.T) {
	o := &orderLog{fakeMem: &fakeMem{freezeAt: 3, caps: map[string]bool{}}, ch: hal.Channel{On: true, VoltsDiv: 1, Probe: 1}}
	b := New(Config{Memory: o, Panel: &orderPanel{o: o}})
	o.b = b
	b.SetFrontEnd(o)
	b.ProbeImage(func(string, ...any) {})
	sleeps := 0
	b.SetSleep(func(time.Duration) { sleeps++ })
	b.StageOffsetDAC(0, 9100)
	if err := b.Acquirer().Arm(); err != nil || sleeps != 1 {
		t.Fatalf("the arm after an offset: %v, %d waits, want 1", err, sleeps)
	}
	o.log, sleeps = nil, 0
	for range 100 {
		b.Platform().Service()
		if err := b.Acquirer().Arm(); err != nil {
			t.Fatal(err)
		}
	}
	if sleeps != 0 || len(o.log) != 100 || slices.ContainsFunc(o.log, func(s string) bool { return s != "arm" }) {
		t.Errorf("100 plain re-arms: %d waits, steps %v", sleeps, o.log)
	}
}

// A roll that starts while the front end settles leaves out what is captured
// until it has.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-015
func TestARollStartsOnASettledFrontEnd(t *testing.T) {
	b := New(Config{Memory: &fakeMem{freezeAt: 3, caps: map[string]bool{}}, Panel: &cs3Log{}})
	now := time.Unix(1000, 0)
	b.SetLog(nil, func() time.Time { return now })
	b.StageOffsetDAC(0, 9100)
	b.Platform().Service()
	b.plan.Mode = hal.RollMode
	b.plan.Request.TimePerDivS = .1
	if err := b.rollStart(hal.StreamSpec{Channels: []int{0}}); err != nil {
		t.Fatal(err)
	}
	if got := b.roll.settle.Sub(now); got != frontEndSettle {
		t.Errorf("chunks are kept from %v after the offset on, want %v", got, frontEndSettle)
	}
}
