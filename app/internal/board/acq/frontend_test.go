// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"math"
	"testing"

	"github.com/labeth/open-dso-core/hal"
)

// writerFE is a front end whose setters leave their writes due.
type writerFE struct {
	frontEnd
	due     bool
	flushes int
}

func (f *writerFE) Pending() bool { return f.due }

func (f *writerFE) Flush() (bool, error) {
	if !f.due {
		return false, nil
	}
	f.due = false
	f.flushes++
	return true, nil
}

// The relay and gain words the front end's setters leave go to the
// hardware at a commit point with no capture armed, or at the next Arm (a
// commit arm), never under an armed capture; an owner leaving its capture
// to another owner of the memory lets them go.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-015
func TestFrontEndWritesWithNothingArmed(t *testing.T) {
	b, _, _ := newTestBoard()
	fe := &writerFE{}
	b.SetFrontEnd(fe)
	fe.due = true
	if !b.FrontEndPending() {
		t.Fatal("a due write not pending")
	}
	b.Platform().Service()
	if fe.flushes != 1 || b.FrontEndPending() {
		t.Fatalf("idle commit point: %d flushes", fe.flushes)
	}
	if err := b.Acquirer().Arm(); err != nil {
		t.Fatal(err)
	}
	n := b.CommitArms()
	fe.due = true
	b.Platform().Service()
	if fe.flushes != 1 {
		t.Fatal("wrote under an armed capture")
	}
	if _, err := b.Acquirer().Wait(context.Background(), 0); err == nil {
		t.Fatal("the fake froze at its first poll")
	}
	b.ReleaseCapture()
	b.Platform().Service()
	if fe.flushes != 2 || b.Acquirer().State() != hal.Idle {
		t.Fatalf("after leaving the capture: %d flushes, state %d", fe.flushes, b.Acquirer().State())
	}
	fe.due = true
	if err := b.Acquirer().Arm(); err != nil {
		t.Fatal(err)
	}
	if fe.flushes != 3 || b.CommitArms() != n+1 {
		t.Fatalf("Arm: %d flushes, %d commit arms", fe.flushes, b.CommitArms()-n)
	}
}

// trimFE is a front end whose calibration trims C1's gain by 5% at
// 1 V/div at the BNC and leaves C2's alone.
type trimFE struct {
	frontEnd
	probe float64
	asked []float64
}

func (f *trimFE) Get(int) hal.Channel {
	return hal.Channel{On: true, VoltsDiv: f.probe, Probe: f.probe}
}

func (f *trimFE) GainTrim(ch int, vdiv float64) float64 {
	f.asked = append(f.asked, vdiv)
	if ch == 0 && vdiv == 1 {
		return 1.05
	}
	return 1
}

// The calibration file's digital gain trim scales a channel's volts: the
// codes the open FPGA records are short by it, so each scale the board
// states (the frame's, the trigger level's, a stream's) carries it, and
// the codes a division with it. The trim is looked up at the range at the
// BNC, the probe taken out.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-091
func TestGainTrimScalesTheVolts(t *testing.T) {
	b, _, _ := newTestBoard()
	fe := &trimFE{probe: 10}
	b.SetFrontEnd(fe)
	if got, want := b.levelScale(0).PerCode, 10*1.05/CodesPerDiv; math.Abs(got-want) > 1e-12 {
		t.Errorf("C1 volts a code %g, want %g", got, want)
	}
	if got, want := b.levelScale(1).PerCode, 10.0/CodesPerDiv; got != want {
		t.Errorf("C2 (no trim) volts a code %g, want %g", got, want)
	}
	if got, want := b.frontEnd.codesPerDiv(0, fe.Get(0)), CodesPerDiv/1.05; math.Abs(got-want) > 1e-12 {
		t.Errorf("C1 codes a division %g, want %g", got, want)
	}
	if s := b.streamScales([]int{0}); len(s) != 1 || math.Abs(s[0].PerCode-10*1.05/(CodesPerDiv*256)) > 1e-12 {
		t.Errorf("C1 stream scale %+v", s)
	}
	for _, v := range fe.asked {
		if v != 1 {
			t.Fatalf("trim looked up at %g V/div, want the BNC's 1", v)
		}
	}
	b.SetFrontEnd(frontEnd{})
	if got := b.levelScale(0).PerCode; got != 1.0/CodesPerDiv {
		t.Errorf("a front end without a trim: %g volts a code", got)
	}
}

// A scope whose front end does not answer still commits a state and captures:
// it runs on at the one range its records are read at, and says so.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-015
func TestAScopeWithoutItsFrontEndRunsOn(t *testing.T) {
	b, _, _ := newTestBoard()
	b.SetFrontEnd(nil)
	fe := b.FrontEnd()
	got, err := fe.Set(0, hal.Channel{On: true, VoltsDiv: .1, OffsetV: 3, Probe: 1, Coupling: hal.AC})
	if err != nil || !got.On || got.OffsetV != 0 || got.Coupling != hal.DC {
		t.Fatalf("a setting without a front end: %+v, %v", got, err)
	}
	if v := b.levelScale(0).PerCode * CodesPerDiv; math.Abs(v-got.VoltsDiv) > 1e-9 || fe.Get(0).VoltsDiv != got.VoltsDiv || fe.Ladder(0)[0].VoltsDiv != got.VoltsDiv {
		t.Fatalf("the records are read at %g V/div, the setting says %g", v, got.VoltsDiv)
	}
	if _, err := fe.SelfCal(context.Background(), nil); err == nil {
		t.Fatal("a self-calibration without a front end")
	}
	if err := b.Acquirer().Arm(); err != nil {
		t.Fatal(err)
	}
}
