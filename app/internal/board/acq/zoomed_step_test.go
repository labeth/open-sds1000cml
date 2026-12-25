// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000-board/analog"
)

// quietTransport takes the front end's writes and keeps none.
type quietTransport struct{}

func (quietTransport) WriteRelay(uint32) error      { return nil }
func (quietTransport) WriteGain(uint8, uint8) error { return nil }

// The 2 and 5 mV/div steps are the 10 mV/div range drawn larger: a code is
// worth 400 uV at all three, and every scale the board states or programs with
// says so, behind a probe too: a level of 4 mV programs the code 4 mV gives,
// on an AC-coupled channel above its mean, and a zone's and a stream's volts
// are the converter's. (A 4 mV level fired at 20 mV at 2 mV/div and at 8 mV at
// 5 mV/div.)
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-014, REQ-SDS-016
func TestZoomedStepsAreOfTheirRange(t *testing.T) {
	const perCode = 400e-6
	for _, vdiv := range []float64{.002, .005, .010} {
		for _, probe := range []float64{1, 10} {
			t.Run(fmt.Sprintf("%g mV/div %gx", vdiv*1e3, probe), func(t *testing.T) {
				b, _, _ := newTestBoard()
				fe := analog.New(quietTransport{}, func(time.Duration) {}, nil)
				b.SetFrontEnd(fe)
				fe.SetProbe(0, probe)
				if err := fe.SetVdivV(0, vdiv); err != nil {
					t.Fatal(err)
				}
				fe.SetOffset(0, .008)
				const offset = 20 // codes of it
				near := func(what string, got, want float64) {
					t.Helper()
					if math.Abs(got-want) > 1e-9*math.Abs(want) {
						t.Errorf("%s: %g, want %g", what, got, want)
					}
				}
				near("volts a code", b.levelScale(0).PerCode, perCode*probe)
				near("volts a stream's word", b.streamScales([]int{0})[0].PerCode, perCode*probe/256)
				if err := b.Trigger().Program(hal.TriggerSpec{Sweep: hal.NormalSweep, Stages: []hal.TrigStage{{
					Node: hal.NodeEdge, Source: hal.Source{Kind: hal.Analog}, Levels: hal.Levels{High: .004 * probe},
				}}}); err != nil {
					t.Fatal(err)
				}
				near("the code of a 4 mV level", float64(b.Staged().TriggerLevel), 128+offset+10)
				in := b.trigInputs()
				near("the code of a zone's 8 mV", float64(in.zoneCode(0, .008*probe)), 128+offset+20)

				rec := RecordFrame(1000)
				for k := range rec.Traces[0].Codes8 {
					rec.Traces[0].Codes8[k] = 140
				}
				b.noteMeans(rec)
				if err := fe.SetCoupling(0, int(hal.AC)); err != nil {
					t.Fatal(err)
				}
				near("the code of 4 mV above the mean", b.levelScale(0).Word(.004*probe), 150)
			})
		}
	}
}
