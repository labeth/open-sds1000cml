// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"testing"
	"time"
)

// autoset presses AUTO and waits until its sweep is over.
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) autoset(t *testing.T) {
	t.Helper()
	if res := r.pc.RemoteKey("auto", true); !res.OK {
		t.Fatalf("AUTO: %+v", res)
	}
	for end := time.Now().Add(120 * time.Second); r.pc.AutosetBusy(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("AUTO does not end")
		}
	}
}

// AUTO fits a signal the same at every press: a narrow pulse, however slow the
// captures come (it was judged by the frame of the setting before: 2 V/div and a
// level on the pulse's foot every other press), and a burst, whose noise between
// two bursts is no signal to time or to put the level in.
// TRLC-LINKS: REQ-SDS-293
func TestAutosetFitsTheSameEveryTime(t *testing.T) {
	for _, x := range []struct {
		spec      string
		every     time.Duration // between two captures
		low, high float64       // the level, V
	}{
		{"pulse,2500,3.3,1.65,duty=0.1", 0, .5, 2.8},
		{"pulse,2500,3.3,1.65,duty=0.1", 1500 * time.Millisecond, .5, 2.8},
		{"sine,1000,3.3,1.65,burst=5:5,noise=0.02", 0, 1.9, 3},
		{"sine,20000,2,0,burst=5:35,noise=0.02", 0, .2, .8},
		{"square,1000,3.3,1.65,burst=5:5,noise=0.02", 0, .5, 2.8},
	} {
		t.Run(fmt.Sprintf("%s every %v", x.spec, x.every), func(t *testing.T) {
			t.Parallel()
			r := reviewRig(t, "scope", x.spec)
			r.sim.SetFrameInterval(x.every)
			for press := range 6 {
				r.autoset(t)
				vdiv, level := r.text(t, "ch1.vdiv"), r.m.State().Trigger.LevelV()
				if vdiv != "500mV" || !(level >= x.low && level <= x.high) {
					t.Errorf("press %d: %s a division, the level at %.3f V, %s: %q", press, vdiv, level, r.text(t, "time.tdiv"), r.pc.PanelStatus().Notice)
				}
			}
		})
	}
}
