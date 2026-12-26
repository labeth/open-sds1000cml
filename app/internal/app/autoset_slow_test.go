// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"math"
	"math/rand"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/siggen"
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

// AUTO shows a bus's bursts the same at every press, whatever the scope was set
// to and wherever in a burst the captures fall: two cycles of the shortest bit of
// the first line (CH1's data; the clock beside it swings as far), 500 mV a
// division. On the CML+ 40 presses gave 2, 5 and 20 us a division, at 500 mV and
// 1 V.
// TRLC-LINKS: REQ-SDS-293
func TestAutosetOfABusIsOneAnswer(t *testing.T) {
	const rigs, presses = 10, 10
	starts := [][3]string{{}, {"5us", "500mV", "0V"}, {"100us", "2V", "0V"}, {"2ms", "200mV", "0V"}, {"1us", "1V", "-3V"}}
	atOnce := rigs
	if raceBuild { // as many as the host gives their captures in time: AUTO ends when none comes for 4 s
		atOnce = 2
	}
	turn := make(chan struct{}, atOnce)
	var mu sync.Mutex
	got := map[string]int{}
	t.Run("rigs", func(t *testing.T) {
		for i := range rigs {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				turn <- struct{}{}
				defer func() { <-turn }()
				at := rand.New(rand.NewSource(int64(i)))
				b := siggen.NewBank(2)
				bus := fmt.Sprintf(",200000,3.3,1.65,data=9f3ac5170081e42b,idle=97e-6,noise=%g", []float64{.01, .04}[i%2])
				if err := b.SetMany(map[int]string{0: "spi.mosi" + bus, 1: "spi.clk" + bus}); err != nil {
					t.Fatal(err)
				}
				r := reviewRigOn(t, "scope", b)
				for range presses {
					r.pc.DefaultSetup()
					if s := starts[at.Intn(len(starts))]; s[0] != "" {
						r.set(t, "time.tdiv", s[0])
						r.set(t, "ch1.vdiv", s[1])
						r.set(t, "ch1.offset", s[2])
					}
					time.Sleep(time.Duration(at.Intn(200)) * time.Millisecond)
					r.autoset(t)
					if v := r.level(); math.Abs(v-1.65) > .25 {
						t.Errorf("the level is %.3f V, want 1.65", v)
					}
					mu.Lock()
					got[fmt.Sprintf("%s a division, %s and %s, triggered on input %d", r.text(t, "time.tdiv"), r.text(t, "ch1.vdiv"), r.text(t, "ch2.vdiv"), r.m.State().Trigger.Source().Index)]++
					mu.Unlock()
				}
			})
		}
	})
	if want := "2us a division, 500mV and 500mV, triggered on input 0"; len(got) != 1 || got[want] != rigs*presses {
		t.Errorf("%d presses gave %v, want %q", rigs*presses, got, want)
	}
}
