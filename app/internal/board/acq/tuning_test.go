// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"math"
	"testing"
	"time"
)

// No knob takes a value that stops the scope: a render period of hours put the screen
// to sleep for good.
// TRLC-LINKS: REQ-SDS-127
func TestTheTuningKnobsAreBounded(t *testing.T) {
	var k Tuning
	k.Defaults(time.Millisecond, true, true)
	const big = math.MaxInt64
	got := k.Tune(TuneVals{ArmSettleUs: big, BusyFillUs: big, MaxRetry: big, RenderMs: big, FillExtraUs: big, HaltSettleUs: big, MatureUs: big, SigK: big, Reinit: big})
	want := TuneVals{ArmSettleUs: 100000, BusyFillUs: 100000, MaxRetry: 100, RenderMs: 1000, FillExtraUs: 100000, HaltSettleUs: 100000, MatureUs: 100000, SigK: 1000}
	if got != want || k.Reinit.Load() != 2 {
		t.Errorf("%+v, reinit %d", got, k.Reinit.Load())
	}
	if got := k.Tune(TuneVals{RenderMs: 20, BusyFillUs: -1, MaxRetry: -1, FillExtraUs: -1, HaltSettleUs: -1}); got.RenderMs != 20 || got.MaxRetry != 100 {
		t.Errorf("a render period of 20 ms: %+v", got)
	}
}
