// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/framecalc"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/simboard"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/scopeapp"
	"github.com/labeth/open-dso-core/siggen"
	"github.com/labeth/open-dso-core/uimodel/panel"
	scope "github.com/labeth/open-sds1000cml/app"
	"github.com/labeth/open-sds1000cml/app/internal/board"
	"github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// liveRig is this scope's own panel, as run builds it (composition.ui, over
// the composition's front end and levels), with the core's capture loop
// running over a simulated board that has an SPI bus on it: MOSI on C1, the
// clock on C2.
type liveRig struct {
	c    *composition
	m    *instrument.Model
	pc   *panel.Controller
	last *atomic.Pointer[sample.Frame]
	sim  *simboard.Board
}

// TRLC-LINKS: REQ-SDS-293
func newLiveRig(t *testing.T) liveRig {
	t.Helper()
	bank := siggen.NewBank(2)
	if err := bank.SetBus(siggen.Bus{
		Kind: "spi", Lines: map[string]int{"clk": 1, "mosi": 0}, Rate: 1e6, Vpp: 3.3, Offset: 1.65,
		Opts: map[string]string{"data": "a53c"},
	}); err != nil {
		t.Fatal(err)
	}
	return newLiveRigOf(t, bank)
}

// newLiveRigOf is newLiveRig with bank's signals on its inputs.
// TRLC-LINKS: REQ-SDS-293
func newLiveRigOf(t *testing.T, bank *siggen.Bank) liveRig {
	t.Helper()
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	sim, err := simboard.New(simboard.Config{Profile: prof, Signals: bank})
	if err != nil {
		t.Fatal(err)
	}
	c := deviceComposition(t)
	m := instrument.New(board.PowerOn(2), nil)
	m.SetTimebases(scopeapi.SupportedTdivs())
	m.OnTrigType(instrument.CarryTrigger) // as scopeapp builds the model
	c.attach(m)
	mask := engine.NewFrameMask() // scopeapp.Options.SoftwareMask
	env := &scopeapp.Env{Mask: mask, Board: sim, Model: m, HALScope: panel.NewHALScope(m, sim, "").WithMask(mask)}
	pc, err := c.ui(env)
	if err != nil {
		t.Fatal(err)
	}
	last := &atomic.Pointer[sample.Frame]{}
	pc.SetFrameSource(func(fn func(*sample.Frame)) { fn(last.Load()) })
	loop, _ := engine.NewHALLoop(engine.HALConfig{
		Board: sim, Instrument: m, IdleWait: time.Millisecond, WaitSlice: time.Millisecond, Mask: mask,
		Publish: func(f *sample.Frame) {
			if _, err := c.afe.Flush(); err != nil { // this scope's own board flushes its front end between captures
				t.Error(err)
			}
			last.Store(f)
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { loop.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return liveRig{c, m, pc, last, sim}
}

// TRLC-LINKS: REQ-SDS-293
func (r liveRig) set(t *testing.T, row, text string) {
	t.Helper()
	if res := r.pc.SheetSet(row, nil, text); !res.OK {
		t.Fatalf("%s %s: %+v", row, text, res)
	}
}

// options are the texts sheet row id offers.
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) options(t *testing.T, id string) (texts []string) {
	t.Helper()
	for _, tab := range r.pc.Sheets().Tabs {
		for _, row := range tab.Rows {
			if row.ID == id {
				for _, o := range row.Options {
					texts = append(texts, o.Text)
				}
			}
		}
	}
	if len(texts) == 0 {
		t.Fatalf("no row %s", id)
	}
	return texts
}

// frame is a frame captured after now.
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) frame(t *testing.T) *sample.Frame {
	t.Helper()
	old, seen := r.last.Load(), 0
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if f := r.last.Load(); f != nil && f != old {
			if old, seen = f, seen+1; seen == 3 { // the first may have been under way
				return f
			}
		}
	}
	t.Fatal("no capture")
	return nil
}

// planned is the plan this scope's own board makes of the state now.
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) planned(t *testing.T) hal.Plan {
	t.Helper()
	p, err := r.c.acq.Planner().Plan(r.m.State().Request())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// offWays are the ways a channel is switched off: its key, its settings row
// (the web page's) and the instrument state itself (SCPI).
var offWays = []struct {
	name string
	off  func(t *testing.T, r liveRig, ch int)
}{
	{"key", func(t *testing.T, r liveRig, ch int) {
		t.Helper()
		if res := r.pc.RemoteKey([]string{"ch1", "ch2"}[ch], true); !res.OK {
			t.Fatalf("the key: %+v", res)
		}
	}},
	{"settings row", func(t *testing.T, r liveRig, ch int) {
		t.Helper()
		r.set(t, []string{"ch1.on", "ch2.on"}[ch], "Off")
	}},
	{"state", func(t *testing.T, r liveRig, ch int) {
		t.Helper()
		if err := r.m.Change(func(s *instrument.State) error { s.Channels[ch].On = false; return nil }); err != nil {
			t.Fatal(err)
		}
		r.pc.SyncLEDs()
	}},
}

// busRow sets the bus: its protocol, C2 the clock and C1 the data (or a one
// line bus on line).
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) busRow(t *testing.T, proto, line string) {
	t.Helper()
	r.set(t, "bus.protocol", proto)
	if line != "" {
		r.set(t, "bus.source", line)
	} else {
		r.set(t, "bus.clk", "CH2")
		r.set(t, "bus.data", "CH1")
	}
	r.pc.SyncLEDs()
}

// The owner's rule, on this scope's own panel, front end and planner: a
// channel switched off under a trigger that is not a bus's gives the other
// one the full one-channel rate at once, whatever read it; the bus decoder
// on it goes off and says so, and the trigger goes to the channel left.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-015
func TestAChannelOffGivesTheOtherTheFullRate(t *testing.T) {
	r := newLiveRig(t)
	r.set(t, "time.tdiv", "50ns")
	for _, typ := range r.options(t, "trig.type") {
		if typ == "Serial" {
			continue
		}
		for _, way := range offWays {
			for ch := range 2 {
				t.Run(fmt.Sprintf("%s/%s/C%d off", typ, way.name, ch+1), func(t *testing.T) {
					defer func() { r.set(t, "ch1.on", "On"); r.set(t, "ch2.on", "On"); r.pc.SyncLEDs() }()
					r.set(t, "trig.type", typ)
					r.set(t, "trig.edge", fmt.Sprintf("C%d Rise", ch+1)) // on the channel that goes
					r.busRow(t, "SPI", "")
					r.set(t, "cmp.math", "C1+C2")
					r.set(t, "meas.pkpk", fmt.Sprintf("C%d", ch+1))
					r.pc.SyncLEDs()
					both := r.planned(t)
					way.off(t, r, ch)
					one := r.planned(t)
					if math.Abs(one.SampleS/both.SampleS-.5) > 1e-6 || !slices.Equal(one.Request.Channels, []int{1 - ch}) {
						t.Errorf("planned %g s a sample of channels %v, both on %g", one.SampleS, one.Request.Channels, both.SampleS)
					}
					if n := r.pc.PanelStatus().Notice; !strings.HasPrefix(n, fmt.Sprintf("CH%d off", ch+1)) || !strings.Contains(n, "bus decode off, math off") {
						t.Errorf("notice %q", n)
					}
					if st := r.m.State(); st.Trigger.Source().Index != 1-ch {
						t.Errorf("the trigger is on C%d", st.Trigger.Source().Index+1)
					}
					r.frame(t)
					if n := r.m.Snapshot().RateNote; n != "" {
						t.Errorf("note %q", n)
					}
				})
			}
		}
	}
}

// A bus trigger of one line: the other channel off is not sampled and the
// trigger goes on at the full rate; its own channel off ends it, on Edge at
// the channel left.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-015
func TestAOneLineBusTriggerLeavesTheFullRate(t *testing.T) {
	for _, way := range offWays {
		t.Run(way.name, func(t *testing.T) {
			r := newLiveRig(t)
			r.set(t, "time.tdiv", "50ns")
			r.busRow(t, "UART", "CH1")
			r.set(t, "trig.type", "Serial")
			r.pc.SyncLEDs()
			both := r.planned(t)
			way.off(t, r, 1)
			if p := r.planned(t); math.Abs(p.SampleS/both.SampleS-.5) > 1e-6 || r.m.State().SerialMode == 0 {
				t.Errorf("C2 off: %g s a sample (both on %g), serial trigger %d", p.SampleS, both.SampleS, r.m.State().SerialMode)
			}
			r.set(t, "ch2.on", "On")
			way.off(t, r, 0)
			st := r.m.State()
			if p := r.planned(t); math.Abs(p.SampleS/both.SampleS-.5) > 1e-6 || st.SerialMode != 0 || st.Trigger.Source().Index != 1 {
				t.Errorf("C1 off: %g s a sample, serial trigger %d, edge on C%d", p.SampleS, st.SerialMode, st.Trigger.Source().Index+1)
			}
		})
	}
}

// The one exception: a bus trigger that decodes two lines keeps the channel
// that is off sampled, its bus decodes, and the notice and the bottom bar's
// note say why. Edge picked then ends both, and the rate is the full one.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-015
func TestATwoLineBusTriggerKeepsTheOffChannel(t *testing.T) {
	for _, way := range offWays {
		t.Run(way.name, func(t *testing.T) {
			r := newLiveRig(t)
			r.set(t, "time.tdiv", "5us")
			for _, ch := range []string{"ch1", "ch2"} {
				r.set(t, ch+".vdiv", "1V")
			}
			r.busRow(t, "SPI", "")
			r.set(t, "trig.type", "Serial")
			r.set(t, "trig.mode", "Auto")
			both := r.planned(t)
			way.off(t, r, 1)
			if n := r.pc.PanelStatus().Notice; way.name != "state" && n != "CH2 off, still sampled: bus trigger" {
				t.Errorf("notice %q", n)
			}
			if p := r.planned(t); p.SampleS != both.SampleS || len(p.Request.Channels) != 2 {
				t.Errorf("C2 off: planned %g s a sample of %v", p.SampleS, p.Request.Channels)
			}
			f := r.frame(t)
			if res := framecalc.Decode(f, framecalc.DecodeParams{Proto: framecalc.ProtoSPI, ChA: 1, ChB: 0}); !res.OK || len(res.Bytes) == 0 {
				t.Errorf("the bus does not decode: %q", res.Error)
			}
			if n := r.m.Snapshot().RateNote; n != "bus trigger" {
				t.Errorf("note %q", n)
			}
			r.set(t, "trig.type", "Edge")
			r.pc.SyncLEDs()
			r.set(t, "time.tdiv", "50ns")
			if p := r.planned(t); len(p.Request.Channels) != 1 || r.m.State().Trigger.Source().Index != 0 {
				t.Errorf("Edge with C2 off: sampled %v, trigger on C%d", p.Request.Channels, r.m.State().Trigger.Source().Index+1)
			}
		})
	}
}
