// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/siggen"
)

// Default setup ends with the trigger on the signal: 0 to 3 V logic, whose low
// side is at the level the setup starts with, triggers at its middle, a line
// without a signal leaves the level at 0 V, and the first picture comes as soon
// as any capture does.
// TRLC-LINKS: REQ-SDS-098
func TestDefaultSetupTriggersInTheMiddle(t *testing.T) {
	synctest.Test(t, testDefaultSetupTriggersInTheMiddle)
}

// testDefaultSetupTriggersInTheMiddle is TestDefaultSetupTriggersInTheMiddle in a bubble: its times are the bubble's, whatever the load.
// TRLC-LINKS: REQ-SDS-098
func testDefaultSetupTriggersInTheMiddle(t *testing.T) {
	for _, x := range []struct {
		c1    string
		level float64
	}{{"square,1000,3,1.5", 1.5}, {"sine,5000,2,-1", -1}, {"dc,0,0,0", 0}} {
		b := siggen.NewBank(2)
		if err := b.SetMany(map[int]string{0: x.c1, 1: "dc,0,0,0"}); err != nil {
			t.Fatal(err)
		}
		r := newLiveRigOf(t, b)
		r.frame(t)
		r.pc.DefaultSetup()
		r.show(t, time.Second)
		if level := r.level(); math.Abs(level-x.level) > .1 {
			t.Errorf("%s: the level is %.3f V, want %g", x.c1, level, x.level)
		}
		if x.level == 0 {
			continue
		}
		for i := range 6 {
			if f := r.frame(t); f.TrigKind != sample.HardwareNode && f.TrigKind != sample.SoftwareRefined {
				t.Errorf("%s: capture %d is not triggered: %v", x.c1, i, f.TrigKind)
			}
		}
	}
}

// show hands the panel, as the display does, each frame there is for d.
// TRLC-LINKS: REQ-SDS-098
func (r liveRig) show(t *testing.T, d time.Duration) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); {
		r.pc.OnFrame(r.frame(t))
	}
}

// level is the trigger level in volts.
// TRLC-LINKS: REQ-SDS-098
func (r liveRig) level() (v float64) {
	_ = r.m.Change(func(s *instrument.State) error { v = s.Trigger.LevelV(); return nil })
	return v
}

// From a clipped trace at 200 mV/div the inputs take a while to show the signal
// after the reset: what is captured meanwhile, made with the new settings, does
// not decide the level. On the CML+ it went to -84 mV of a 3.3 V logic line.
// TRLC-LINKS: REQ-SDS-098
func TestDefaultSetupLevelFromAClippedTrace(t *testing.T) {
	synctest.Test(t, testDefaultSetupLevelFromAClippedTrace)
}

// testDefaultSetupLevelFromAClippedTrace is TestDefaultSetupLevelFromAClippedTrace in a bubble: its times are the bubble's, whatever the load.
// TRLC-LINKS: REQ-SDS-098
func testDefaultSetupLevelFromAClippedTrace(t *testing.T) {
	const line, unsettled = "square,20000,3.3,1.65", "square,3000,4,-0.084"
	b := siggen.NewBank(2)
	put := func(c1 string) {
		if err := b.SetMany(map[int]string{0: c1, 1: "dc,0,0,0"}); err != nil {
			t.Fatal(err)
		}
	}
	put(line)
	r := newLiveRigOf(t, b)
	for range 5 {
		r.set(t, "ch1.vdiv", "200mV")
		r.show(t, 50*time.Millisecond)
		put(unsettled)
		r.pc.DefaultSetup()
		r.show(t, 150*time.Millisecond)
		if v := r.level(); v != 0 {
			t.Fatalf("the level is %.3f V before the inputs have settled", v)
		}
		put(line)
		for t0 := time.Now(); r.level() == 0 && time.Since(t0) < time.Minute; { // a loaded computer's captures come late
			r.pc.OnFrame(r.frame(t))
		}
		if v := r.level(); math.Abs(v-1.65) > .1 {
			t.Errorf("the level is %.3f V, want 1.65", v)
		}
	}
}

// From an offset of -3 V the trace drifts back for longer than the inputs' settling
// time: the level waits until it stands. On the CML+ it went to 1.07 to 1.44 V.
// TRLC-LINKS: REQ-SDS-098
func TestDefaultSetupLevelWaitsForTheOffset(t *testing.T) {
	synctest.Test(t, testDefaultSetupLevelWaitsForTheOffset)
}

// testDefaultSetupLevelWaitsForTheOffset is TestDefaultSetupLevelWaitsForTheOffset in a bubble: its times are the bubble's, whatever the load.
// TRLC-LINKS: REQ-SDS-098
func testDefaultSetupLevelWaitsForTheOffset(t *testing.T) {
	b := siggen.NewBank(2)
	line := func(low float64) {
		if err := b.SetMany(map[int]string{0: fmt.Sprintf("square,20000,3.3,%.3f", 1.65-low), 1: "dc,0,0,0"}); err != nil {
			t.Fatal(err)
		}
	}
	line(0)
	r := newLiveRigOf(t, b)
	for range 3 {
		r.set(t, "ch1.vdiv", "1V")
		r.set(t, "ch1.offset", "-3V")
		r.show(t, 50*time.Millisecond)
		r.pc.DefaultSetup()
		for t0 := time.Now(); time.Since(t0) < time.Second; { // a time constant of 120 ms
			line(3 * math.Exp(-time.Since(t0).Seconds()/.12))
			r.pc.OnFrame(r.frame(t))
		}
		line(0)
		r.show(t, 500*time.Millisecond)
		if v := r.level(); math.Abs(v-1.65) > .15 {
			t.Errorf("the level is %.3f V, want 1.65", v)
		}
	}
}
