// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// runningMem is a fabric that refuses an arm while a capture runs, and whose
// first left halts time out. A loaded image runs nothing.
type runningMem struct {
	*drumMem
	runs bool
	left int
}

func (m *runningMem) Arm(ctx context.Context, c sramcapture.Config) error {
	if m.runs {
		return sramcapture.ErrRuns
	}
	m.runs = true
	return m.drumMem.Arm(ctx, c)
}

func (m *runningMem) Halt(ctx context.Context) error {
	if m.left--; m.left >= 0 {
		return context.DeadlineExceeded
	}
	m.runs = false
	return m.drumMem.Halt(ctx)
}

func (m *runningMem) Configure(load func() error) error {
	m.runs = false
	return m.drumMem.Configure(load)
}

// A capture whose halt timed out is ended by the next arm, by another halt or by
// its image loaded again, and the arm is taken.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-005
func TestAnArmEndsTheCaptureThatDidNotHalt(t *testing.T) {
	for _, c := range []struct {
		fails, reloads int
		says           string
	}{{1, 0, "another halt ended it"}, {100, 1, "the image loaded again ended it"}} {
		b, dm, _ := newDrumBoard(t)
		sw := &switcher{}
		b.SetImages(sw)
		if err := b.LoadImage(ImageQualify); err != nil {
			t.Fatal(err)
		}
		sw.loaded = ""
		m := &runningMem{drumMem: dm}
		b.mem = m
		var log strings.Builder
		b.SetLog(func(f string, a ...any) { fmt.Fprintf(&log, f+"\n", a...) }, nil)
		beats := 0
		b.SetBeat(func() { beats++ })
		p, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 1e-3})
		if err != nil {
			t.Fatal(err)
		}
		a := b.Acquirer()
		if err := a.Configure(p); err != nil {
			t.Fatal(err)
		}
		if err := a.Arm(); err != nil {
			t.Fatal(err)
		}
		reloads := b.reloads
		m.left = c.fails
		if a.Stop() == nil {
			t.Fatal("the halt did not time out")
		}
		if err := a.Arm(); err != nil || a.State() != hal.Armed || len(m.armed) != 2 {
			t.Fatalf("%d halts timed out: the arm after: %v, state %v, %d captures", c.fails, err, a.State(), len(m.armed))
		}
		if n := int(b.reloads - reloads); n != c.reloads || c.reloads > 0 && sw.loaded != "qualify" {
			t.Errorf("%d halts timed out: %d image loads, the last %q", c.fails, n, sw.loaded)
		}
		if !strings.Contains(log.String(), c.says) || beats == 0 {
			t.Errorf("%d halts timed out: %d beats, the log says %q", c.fails, beats, log.String())
		}
	}
}

// A stream's start ends such a capture too, and only that refusal is one to
// recover from.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-005
func TestAStartEndsTheCaptureThatDidNotHalt(t *testing.T) {
	b, dm, _ := newDrumBoard(t)
	b.mem = &runningMem{drumMem: dm, runs: true}
	refused := errors.New("refused")
	for _, c := range []struct {
		first, want error
		starts      int
	}{{sramcapture.ErrRuns, nil, 2}, {refused, refused, 1}, {nil, nil, 1}} {
		b.state = hal.Armed
		starts := 0
		err := b.StartCapture(t.Context(), func(context.Context) error {
			if starts++; starts == 1 {
				return c.first
			}
			return nil
		})
		if !errors.Is(err, c.want) || starts != c.starts || b.state != hal.Armed {
			t.Errorf("a start answered %v: %v after %d, state %v", c.first, err, starts, b.state)
		}
	}
}

// Without an image to load, an arm that cannot end the capture says so, and the
// application hears of it.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-005
func TestAnArmThatCannotEndTheCaptureIsALoss(t *testing.T) {
	b, dm, _ := newDrumBoard(t)
	b.images = nil
	b.mem = &runningMem{drumMem: dm, runs: true, left: 100}
	var lost error
	b.SetLost(func(err error) { lost = err })
	err := b.StartCapture(t.Context(), func(context.Context) error { return sramcapture.ErrRuns })
	if !errors.Is(err, errNoReload) || !errors.Is(lost, errNoReload) {
		t.Fatalf("%v; the application hears %v", err, lost)
	}
}

// A fabric that refuses an arm after a halt and after a load is a loss, told
// once an arm.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-005
func TestAFabricThatRefusesEveryArmIsALoss(t *testing.T) {
	b, _, _ := newDrumBoard(t)
	losses, starts := 0, 0
	b.SetLost(func(error) { losses++ })
	err := b.StartCapture(t.Context(), func(context.Context) error { starts++; return sramcapture.ErrRuns })
	if !errors.Is(err, sramcapture.ErrRuns) || losses != 1 || starts != 3 {
		t.Fatalf("%v: %d losses after %d arms", err, losses, starts)
	}
}

// unqualifiedMem is a fabric whose image has no trigger qualifiers.
type unqualifiedMem struct{ *drumMem }

// TRLC-LINKS: REQ-SDS-011
func (unqualifiedMem) Arm(context.Context, sramcapture.Config) error {
	return sramcapture.ErrNoQualifiers
}

// An arm whose image was replaced since its plan, by a stream's without the
// trigger's qualifiers, is refused as something that passes: the engine plans it
// again and tells no fault.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-011
func TestAnArmOnAnotherImageIsPlannedAgain(t *testing.T) {
	b, dm, _ := newDrumBoard(t)
	b.mem = unqualifiedMem{dm}
	p, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 1e-3})
	if err != nil {
		t.Fatal(err)
	}
	a := b.Acquirer()
	if err := a.Configure(p); err != nil {
		t.Fatal(err)
	}
	if err := a.Arm(); !hal.Passes(err) {
		t.Errorf("the arm: %v, want a refusal that passes", err)
	}
}
