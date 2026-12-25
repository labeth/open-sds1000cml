// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labeth/open-dso-core/framecalc"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/siggen"
)

// A key ends a search for a bus that is none (a 10 MHz clock beside an open
// input) at once and then does its own job, on the settings from before AUTO:
// Run/Stop stops the scope, Menu opens the menu, F1 goes to SCOPE. On the CML+
// none did anything for the ten seconds the search took.
// TRLC-LINKS: REQ-SDS-293
func TestAKeyEndsTheBusSearch(t *testing.T) {
	for _, x := range []struct {
		key string
		did func(r liveRig) bool
	}{
		{"run", func(r liveRig) bool { return !r.m.State().Running }},
		{"menu", func(r liveRig) bool { return r.pc.PanelStatus().Sheet.Open }},
		{"f1", func(r liveRig) bool { return r.pc.PanelStatus().Workspace == "SCOPE" }},
		{"auto", func(r liveRig) bool { return r.m.State().Running }},
	} {
		for _, after := range []time.Duration{100 * time.Millisecond, 700 * time.Millisecond} {
			t.Run(fmt.Sprintf("%s after %v", x.key, after), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) { aKeyEndsTheBusSearch(t, x.key, x.did, after) })
			})
		}
	}
}

// aKeyEndsTheBusSearch presses key a time after AUTO's search began and wants
// its job (did) done at once. It runs in a bubble: its times are the bubble's,
// whatever the load.
// TRLC-LINKS: REQ-SDS-293
func aKeyEndsTheBusSearch(t *testing.T, key string, did func(r liveRig) bool, after time.Duration) {
	t.Helper()
	b := siggen.NewBank(2)
	if err := b.SetMany(map[int]string{0: "square,10000300,3.3,1.65,noise=0.05", 1: "noise,0,0.6,0"}); err != nil {
		t.Fatal(err)
	}
	r := reviewRigOn(t, "bus", b)
	r.set(t, "time.tdiv", "5ms")
	if res := r.pc.RemoteKey("auto", false); !res.OK {
		t.Fatalf("AUTO: %+v", res)
	}
	for end := time.Now().Add(30 * time.Second); !r.pc.PanelStatus().Display.DecDetecting; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no search began")
		}
	}
	time.Sleep(after)
	t0 := time.Now()
	r.pc.Input(hal.InputEvent{Kind: hal.KeyEvent, Key: key, Down: true, Source: hal.FromPanel})
	for r.pc.AutosetBusy() || !did(r) {
		if time.Since(t0) > 1500*time.Millisecond {
			t.Fatalf("AUTO runs: %v, the key's job done: %v", r.pc.AutosetBusy(), did(r))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if td, vd := r.text(t, "time.tdiv"), r.text(t, "ch1.vdiv"); td != "5ms" || vd != "1V" {
		t.Errorf("left at %s and %s a division, want 5ms and 1V", td, vd)
	}
}

// AUTO in Bus leaves the level in the middle of the bus's lines from every
// timebase, and an edge trigger on one of them. On the CML+ 22 of 140 presses
// from 100 us to 2 ms a division left it at 0.68 to 1.33 V.
// TRLC-LINKS: REQ-SDS-293
func TestBusAutoLevelFromEveryTimebase(t *testing.T) {
	for _, bus := range []struct {
		name   string
		lines  map[int]string
		proto  int
		source []int // the inputs the trigger may watch
	}{
		{"uart", map[int]string{0: "uart,115200,3.3,1.65,data=48656c6c6f,idle=3e-3,noise=0.03", 1: "dc,0,0,0"}, framecalc.ProtoUART, []int{0}},
		{"can", map[int]string{0: "can,500000,3.3,1.65,idle=1e-3,noise=0.03", 1: "dc,0,0,0"}, framecalc.ProtoCAN, []int{0}},
		{"spi", map[int]string{0: "spi.mosi,200000,3.3,1.65,data=48656c6c6f20776f,idle=97e-6,noise=0.03", 1: "spi.clk,200000,3.3,1.65,data=48656c6c6f20776f,idle=97e-6,noise=0.03"}, framecalc.ProtoSPI, []int{0, 1}},
	} {
		t.Run(bus.name, func(t *testing.T) {
			t.Parallel()
			b := siggen.NewBank(2)
			if err := b.SetMany(bus.lines); err != nil {
				t.Fatal(err)
			}
			r := reviewRigOn(t, "bus", b)
			for _, td := range []string{"100us", "200us", "1ms", "2ms", "100us", "2ms"} {
				r.set(t, "time.tdiv", td)
				r.set(t, "trig.edge", "C2 Rise")
				r.autoset(t)
				st := r.pc.PanelStatus().Display
				if st.DecProto != bus.proto {
					t.Errorf("from %s: %s", td, st.DecNote)
				}
				if v := r.level(); math.Abs(v-1.65) > .3 {
					t.Errorf("from %s: the level is %.2f V, want 1.65", td, v)
				}
				on := false
				for _, in := range bus.source {
					on = on || r.m.State().Trigger.Source().Index == in
				}
				if !on {
					t.Errorf("from %s: the trigger watches input %d", td, r.m.State().Trigger.Source().Index)
				}
			}
		})
	}
}
