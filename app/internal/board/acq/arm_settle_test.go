// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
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

// A V/div, offset or level change is on the DACs, and has had its time to
// settle, before the capture it is for starts; an arm with nothing changed
// waits for nothing. (The offset and level went out at the owner's next turn,
// after the arm: the trace stepped inside the first record.)
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-015
func TestTheFrontEndSettlesBeforeTheArm(t *testing.T) {
	o := &orderLog{fakeMem: &fakeMem{freezeAt: 3, caps: map[string]bool{}}, ch: hal.Channel{On: true, VoltsDiv: 1, Probe: 1}}
	b := New(Config{Memory: o, Panel: &orderPanel{o: o}})
	o.b = b
	b.SetFrontEnd(o)
	b.ProbeImage(func(string, ...any) {})
	now := time.Unix(1000, 0)
	b.SetLog(nil, func() time.Time { return now })
	b.SetSleep(func(d time.Duration) {
		now = now.Add(d)
		o.log = append(o.log, "settle "+d.String())
	})
	step := func(name string, want ...string) {
		t.Helper()
		o.log = nil
		if err := b.Acquirer().Arm(); err != nil {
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
	now = now.Add(35 * time.Millisecond)
	step("half settled", "settle 15ms", "arm")
	b.StageOffsetDAC(0, 9250)
	b.Platform().Service()
	now = now.Add(10 * time.Millisecond)
	b.StageLevelDAC(31100)
	step("a level after an offset", "level", "settle 40ms", "arm")
	b.StageOffsetDAC(0, 9300)
	b.Platform().Service()
	now = now.Add(time.Second)
	step("settled long ago", "arm")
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
