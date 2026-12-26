// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/siggen"
)

// press presses key on the panel, as the page does.
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) press(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if res := r.pc.RemoteKey(k, true); !res.OK {
			t.Fatalf("%s: %+v", k, res)
		}
	}
}

// AUTO shows the signal whatever the scope was left at: in Normal, a single shot
// waiting, the horizontal position moved, right after Default setup, and with
// every channel switched off, where no capture could come and it stood for twenty
// seconds before it gave up.
// TRLC-LINKS: REQ-SDS-293
func TestAutosetWhateverTheScopeWasLeftAt(t *testing.T) {
	const both, mosi = ",200000,3.3,1.65,data=9f3ac5170081e42b,idle=97e-6,noise=0.01", "spi.mosi"
	left := func(t *testing.T, r liveRig) { // as the bench left it
		t.Helper()
		r.set(t, "time.tdiv", "1us")
		r.set(t, "trig.mode", "Normal")
		r.press(t, "single")
		if res := r.pc.RemoteKnob("horizpos", -1, 3, true); !res.OK {
			t.Fatalf("horizontal position: %+v", res)
		}
	}
	for _, x := range []struct {
		name, ws, c2 string
		before       func(t *testing.T, r liveRig)
		on           [2]bool // the channels on after it
		fails        bool    // no signal: the channels are off as before
	}{
		{"a single shot waiting", "scope", "spi.clk" + both, left, [2]bool{true, true}, false},
		{"right after Default setup", "scope", "spi.clk" + both, func(t *testing.T, r liveRig) {
			t.Helper()
			left(t, r)
			r.press(t, "defaultsetup")
		}, [2]bool{true, true}, false},
		{"no channel on", "scope", "spi.clk" + both, func(t *testing.T, r liveRig) {
			t.Helper()
			r.press(t, "ch2", "ch1")
			left(t, r)
		}, [2]bool{true, true}, false},
		{"no channel on, a signal on one", "scope", "dc,0,0,0", func(t *testing.T, r liveRig) {
			t.Helper()
			r.press(t, "ch2", "ch1")
			left(t, r)
		}, [2]bool{true, false}, false},
		{"no channel on in BUS", "bus", "spi.clk" + both, func(t *testing.T, r liveRig) {
			t.Helper()
			r.press(t, "ch2", "ch1")
			left(t, r)
		}, [2]bool{true, true}, false},
		{"no channel on and no signal", "scope", "", func(t *testing.T, r liveRig) {
			t.Helper()
			r.press(t, "ch2", "ch1")
			left(t, r)
		}, [2]bool{}, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			b := siggen.NewBank(2)
			sig := map[int]string{0: mosi + both, 1: x.c2}
			if x.fails {
				sig = map[int]string{0: "dc,0,0,0", 1: "dc,0,0,0"}
			}
			if err := b.SetMany(sig); err != nil {
				t.Fatal(err)
			}
			r := reviewRigOn(t, x.ws, b)
			r.frame(t)
			x.before(t, r)
			seq := r.last.Load().Seq
			r.autoset(t)
			s, note := r.m.State(), r.pc.PanelStatus().Notice
			if got := r.last.Load().Seq; got < seq+3 {
				t.Errorf("AUTO saw %d captures", got-seq)
			}
			if strings.Contains(note, "no captures") || !x.fails && strings.Contains(note, "no signal") {
				t.Errorf("AUTO says %q", note)
			}
			if got := [2]bool{s.Channels[0].On, s.Channels[1].On}; got != x.on {
				t.Errorf("the channels on are %v, want %v: %q", got, x.on, note)
			}
			if !x.fails && (s.Single || !s.Running) {
				t.Errorf("AUTO left the scope running %v, a single shot %v: %q", s.Running, s.Single, note)
			}
		})
	}
}
