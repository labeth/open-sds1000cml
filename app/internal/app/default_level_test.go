// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"math"
	"testing"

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
		r.pc.OnFrame(r.frame(t)) // the display hands the panel each frame it draws
		for range 6 {
			r.pc.OnFrame(r.frame(t))
		}
		var level float64
		_ = r.m.Change(func(s *instrument.State) error { level = s.Trigger.LevelV(); return nil })
		if math.Abs(level-x.level) > .1 {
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
