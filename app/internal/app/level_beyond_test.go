// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"testing"

	"github.com/labeth/open-dso-core/siggen"
)

// The trigger level is set past the converters' range and the signal passes
// it: NORMAL shows every capture, triggered, and none is counted false. The
// screen stood still, with nothing to say why.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-011
func TestALevelBeyondTheRangeStillTriggers(t *testing.T) {
	bank := siggen.NewBank(2)
	if err := bank.Set(0, "square,1e6,6.6,0"); err != nil {
		t.Fatal(err)
	}
	r := newLiveRigOf(t, bank)
	r.frame(t)
	r.set(t, "ch1.vdiv", "200mV")
	r.set(t, "time.tdiv", "100ns")                                   // the record at the full rate: a decimated one keeps the board's trigger unchecked
	if v := r.c.levels.SetTrigLevel(1.59, 0); v < 1.55 || v > 1.63 { // the top of the screen is 0.8 V, the converters' end about 1 V
		t.Fatalf("the level is at %g V", v)
	}
	r.m.SetNorm(true)
	r.frame(t)
	before := r.m.Snapshot().FalseTriggers
	for range 3 {
		if f := r.frame(t); !f.Status.Triggered {
			t.Errorf("a capture untriggered: %+v", f.Status)
		}
	}
	if n := r.m.Snapshot().FalseTriggers - before; n != 0 {
		t.Errorf("%d triggers counted false", n)
	}
}
