// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/framecalc"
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
	m    *instrument.Model
	pc   *panel.Controller
	last *atomic.Pointer[sample.Frame]
}

// TRLC-LINKS: REQ-SDS-293
func newLiveRig(t *testing.T) liveRig {
	t.Helper()
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	bank := siggen.NewBank(2)
	if err := bank.SetBus(siggen.Bus{
		Kind: "spi", Lines: map[string]int{"clk": 1, "mosi": 0}, Rate: 1e6, Vpp: 3.3, Offset: 1.65,
		Opts: map[string]string{"data": "a53c"},
	}); err != nil {
		t.Fatal(err)
	}
	sim, err := simboard.New(simboard.Config{Profile: prof, Signals: bank})
	if err != nil {
		t.Fatal(err)
	}
	c := deviceComposition(t)
	m := instrument.New(board.PowerOn(2), nil)
	m.SetTimebases(scopeapi.SupportedTdivs())
	c.attach(m)
	env := &scopeapp.Env{Board: sim, Model: m, HALScope: panel.NewHALScope(m, sim, "")}
	pc, err := c.ui(env)
	if err != nil {
		t.Fatal(err)
	}
	last := &atomic.Pointer[sample.Frame]{}
	pc.SetFrameSource(func(fn func(*sample.Frame)) { fn(last.Load()) })
	loop, _ := engine.NewHALLoop(engine.HALConfig{
		Board: sim, Instrument: m, IdleWait: time.Millisecond, WaitSlice: time.Millisecond,
		Publish: func(f *sample.Frame) { last.Store(f) },
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { loop.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return liveRig{m, pc, last}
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

// On this scope's own panel a channel switched off stays captured while a
// decoder, a measurement or the math reads it, under every trigger type: the
// frames hold its samples, the bus decodes, and the key's notice and the
// bottom bar's note name the same readers. The core's own test ran over the
// core's front end, whose method this scope's lacked: the clock on C2 was
// flat here.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-015
func TestHiddenChannelIsCapturedForItsReaders(t *testing.T) {
	r := newLiveRig(t)
	r.set(t, "time.tdiv", "5us")
	for _, ch := range []string{"ch1", "ch2"} {
		r.set(t, ch+".vdiv", "1V")
	}
	r.set(t, "bus.clk", "CH2")
	r.set(t, "bus.data", "CH1")
	r.pc.SyncLEDs()
	decoder := func(v string) func() { return func() { r.set(t, "bus.protocol", v); r.pc.SyncLEDs() } }
	readers := []struct {
		name, note string
		on, off    func()
	}{
		{"decoder", "bus decode", decoder("SPI"), decoder("Off")},
		{"measurement", "measured", func() { r.set(t, "meas.pkpk", "C2") }, func() { r.set(t, "meas.pkpk", "Off") }},
		{"math", "math", func() { r.set(t, "cmp.math", "C1+C2") }, func() { r.set(t, "cmp.math", "Off") }},
	}
	for _, typ := range r.options(t, "trig.type") {
		for _, x := range readers {
			t.Run(typ+"/"+x.name, func(t *testing.T) {
				r.set(t, "trig.type", "Edge")
				x.on()
				defer func() { r.set(t, "ch2.on", "On"); r.set(t, "trig.type", "Edge"); x.off() }()
				if typ == "Serial" && x.name != "decoder" {
					decoder("SPI")() // the serial trigger is on the decoder's bus
					defer decoder("Off")()
				}
				r.set(t, "trig.type", typ)
				r.set(t, "trig.mode", "Auto")
				if typ != "Serial" {
					r.set(t, "trig.edge", "C1 Rise")
				}
				if res := r.pc.RemoteKey("ch2", true); !res.OK {
					t.Fatalf("the CH2 key: %+v", res)
				}
				note, ok := strings.CutPrefix(r.pc.PanelStatus().Notice, "CH2 off, still sampled: ")
				if !ok || !strings.Contains(note, x.note) && typ != "Serial" {
					t.Fatalf("notice %q", r.pc.PanelStatus().Notice)
				}
				f := r.frame(t)
				var codes []uint8
				for i := range f.Traces {
					if f.Traces[i].Ch == 1 {
						codes = sample.View8Frame(f).Traces[i].Codes8
					}
				}
				if len(codes) == 0 || slices.Max(codes)-slices.Min(codes) < 50 {
					t.Fatal("CH2 is off and read: the frame holds no signal of it")
				}
				if got := r.m.Snapshot().RateNote; got != note {
					t.Errorf("the notice names %q, the bottom bar %q", note, got)
				}
				if x.name == "decoder" {
					res := framecalc.Decode(f, framecalc.DecodeParams{Proto: framecalc.ProtoSPI, ChA: 1, ChB: 0})
					if !res.OK || len(res.Bytes) == 0 {
						t.Errorf("the bus does not decode: %q", res.Error)
					}
				}
			})
		}
	}
}
