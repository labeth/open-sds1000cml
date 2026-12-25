// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/siggen"
	"github.com/labeth/open-dso-core/uimodel/panel"
	"github.com/labeth/open-dso-core/uimodel/wsview"
)

// The usability review's findings, asked of this scope's own panel over the
// simulated board. A test that fails is a finding that holds here.

// reviewRig is the live rig with signal c1 on C1 and nothing on C2, C1 at
// 1 V/div on a 1x probe, an edge trigger at 0 V, in workspace ws. The panel
// analyses the captures as they come.
// TRLC-LINKS: REQ-SDS-293
func reviewRig(t *testing.T, ws, c1 string) liveRig {
	t.Helper()
	b := siggen.NewBank(2)
	if err := b.SetMany(map[int]string{0: c1, 1: "dc,0,0,0"}); err != nil {
		t.Fatal(err)
	}
	return reviewRigOn(t, ws, b)
}

// reviewRigOn is reviewRig with bank b's signals.
// TRLC-LINKS: REQ-SDS-293
func reviewRigOn(t *testing.T, ws string, b *siggen.Bank) liveRig {
	t.Helper()
	r := newLiveRigOf(t, b)
	for _, row := range [][2]string{
		{"ch1.probe", "1x"},
		{"ch1.vdiv", "1V"},
		{"ch1.offset", "0V"},
		{"time.tdiv", "200us"},
		{"trig.type", "Edge"},
		{"trig.edge", "C1 Rise"},
		{"trig.level", "0V"},
		{"trig.mode", "Auto"},
	} {
		r.set(t, row[0], row[1])
	}
	if res := r.pc.RemoteWorkspace(ws); !res.OK {
		t.Fatalf("workspace %s: %+v", ws, res)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				if f := r.last.Load(); f != nil {
					r.pc.OnFrame(f)
				}
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
	return r
}

// statRow is MEASURE's row called name once it has counted n captures.
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) statRow(t *testing.T, name string, n int) (row wsview.StatRow, pane *wsview.MeasPane) {
	t.Helper()
	for range 40 {
		for range n {
			r.frame(t)
		}
		pane = r.pc.HUD(2).UI.Meas
		for _, row = range pane.Stats {
			var got int
			if _, err := fmt.Sscan(row.N, &got); err == nil && row.Name == name && got >= n {
				return row, pane
			}
		}
	}
	t.Fatalf("no row %q of %d captures: %+v", name, n, pane)
	return row, pane
}

// 2: a trace driven past the converter's range, or off the screen, has no
// peak to read: the reading says so.
// TRLC-LINKS: REQ-SDS-293
func TestReviewAClippedTraceSaysSo(t *testing.T) {
	for _, x := range [][2]string{{"ch1.vdiv", "200mV"}, {"ch1.offset", "4V"}} {
		t.Run(x[0], func(t *testing.T) {
			r := reviewRig(t, "measure", "square,1000,3,0")
			r.set(t, "meas.pkpk", "C1")
			r.set(t, x[0], x[1])
			row, pane := r.statRow(t, "CH1 Vpp", 5)
			if !strings.Contains(strings.ToLower(fmt.Sprintf("%+v", *pane)), "clip") {
				t.Errorf("3 V p-p at %s %s reads Vpp %s and nothing says it is clipped", x[0], x[1], row.Now)
			}
		})
	}
}

// 3: an edge faster than the samples show is not a rise time of 0.8 samples
// with no spread.
// TRLC-LINKS: REQ-SDS-293
func TestReviewARiseUnderASampleIsABound(t *testing.T) {
	r := reviewRig(t, "measure", "square,1000,3,0")
	r.set(t, "meas.rise", "C1")
	row, _ := r.statRow(t, "CH1 Rise", 5)
	if row.Now != "—" && !strings.HasPrefix(row.Now, "<") {
		t.Errorf("an instant edge sampled every %.3g ns reads rise %s, deviation %s", r.last.Load().SampleS*1e9, row.Now, row.Sdev)
	}
}

// 4: a sine is no bus: Auto leaves the decoder off and the trigger as set.
// TRLC-LINKS: REQ-SDS-293
func TestReviewASineIsNoBus(t *testing.T) {
	r := reviewRig(t, "bus", "sine,2500,3,0,noise=0.02")
	r.set(t, "trig.level", "0.5V")
	before := r.m.State().Trigger
	r.set(t, "bus.protocol", "Auto")
	notice := ""
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && !strings.HasPrefix(notice, "AUTO: "); time.Sleep(20 * time.Millisecond) {
		notice = r.pc.PanelStatus().Notice
	}
	proto := r.text(t, "bus.protocol")
	st := r.m.State()
	if proto != "Off" || st.SerialMode != 0 || st.Trigger.Type != before.Type || st.Trigger.LevelV() != before.LevelV() {
		t.Errorf("%q: decoder %s, serial trigger %d, type %v level %g (was %v %g)", notice, proto, st.SerialMode, st.Trigger.Type, st.Trigger.LevelV(), before.Type, before.LevelV())
	}
}

// 4: nor does a sine beside a UART make it anything else: Auto finds the UART.
// TRLC-LINKS: REQ-SDS-293
func TestReviewAUARTBesideASineIsTheBus(t *testing.T) {
	for _, tx := range []int{0, 1} {
		t.Run(fmt.Sprintf("on CH%d", tx+1), func(t *testing.T) {
			b := siggen.NewBank(2)
			if err := b.SetMany(map[int]string{1 - tx: "sine,2500,2,0,noise=0.02"}); err != nil {
				t.Fatal(err)
			}
			if err := b.SetBus(siggen.Bus{Kind: "uart", Lines: map[string]int{"tx": tx}, Rate: 115200, Vpp: 3.3, Offset: 1.65, Opts: map[string]string{"data": "48656c6c6f"}}); err != nil {
				t.Fatal(err)
			}
			r := reviewRigOn(t, "bus", b)
			for _, row := range [][2]string{{"trig.edge", fmt.Sprintf("C%d Fall", tx+1)}, {"trig.level", "1.65V"}, {"bus.protocol", "Auto"}} {
				r.set(t, row[0], row[1])
			}
			for end := time.Now().Add(60 * time.Second); r.text(t, "bus.protocol") != "UART"; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("decoder %s: %q", r.text(t, "bus.protocol"), r.pc.PanelStatus().Notice)
				}
			}
			if src := r.text(t, "bus.source"); src != fmt.Sprintf("CH%d", tx+1) {
				t.Errorf("the UART on CH%d is read from %s", tx+1, src)
			}
		})
	}
}

// text is sheet row id's value as it reads.
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) text(t *testing.T, id string) string {
	t.Helper()
	for _, tab := range r.pc.Sheets().Tabs {
		for _, row := range tab.Rows {
			if row.ID == id {
				return row.Text
			}
		}
	}
	t.Fatalf("no row %s", id)
	return ""
}

// 5: the UART rates are in order, and MIDI's rate does not stay as UART's.
// TRLC-LINKS: REQ-SDS-293
func TestReviewBaudsInOrder(t *testing.T) {
	r := reviewRig(t, "bus", "dc,0,0,0")
	was := r.text(t, "bus.baud")
	r.set(t, "bus.protocol", "MIDI")
	r.set(t, "bus.protocol", "UART")
	if got := r.text(t, "bus.baud"); got != was {
		t.Errorf("UART after MIDI is at %s, was %s", got, was)
	}
	r.set(t, "bus.baud", "31250")
	var rates []int
	for _, tab := range r.pc.Sheets().Tabs {
		for _, row := range tab.Rows {
			for _, o := range row.Options {
				if row.ID == "bus.baud" {
					rates = append(rates, o.Value)
				}
			}
		}
	}
	if len(rates) == 0 || !slices.IsSorted(rates) {
		t.Errorf("the rates offered: %v", rates)
	}
}

// 6: the level stays through the trigger types.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-011
func TestReviewTheLevelStaysThroughTheTypes(t *testing.T) {
	r := reviewRig(t, "scope", "square,1000,3,1.5")
	r.set(t, "trig.level", "1.5V")
	for _, typ := range []string{"Pulse", "Slope", "Video", "Edge"} {
		r.set(t, "trig.type", typ)
		if got := r.text(t, "trig.level"); got != "1.5V" {
			t.Errorf("%s: level %s", typ, got)
		}
	}
}

// 7: a reference is drawn at the live V/div (render, by its RefVdiv), so its
// row does not give the V/div it was stored at as the one it is shown at.
// TRLC-LINKS: REQ-SDS-293
func TestReviewAReferenceNamesTheScaleItIsDrawnAt(t *testing.T) {
	r := reviewRig(t, "compare", "sine,1000,4,0")
	r.frame(t)
	if res := r.pc.SheetAction("cmp.store_a", "store"); !res.OK {
		t.Fatalf("store: %+v", res)
	}
	r.set(t, "ch1.vdiv", "2V")
	r.frame(t)
	for _, row := range r.pc.HUD(2).UI.Cmp.Rows {
		if row.Name == "REF A" && !strings.Contains(row.Info, "2V/div") && !strings.Contains(row.Info, "tored at") {
			t.Errorf("drawn at 2 V/div, its row says %q", row.Info)
		}
	}
}

// 8: readings that differ have a deviation.
// TRLC-LINKS: REQ-SDS-293
func TestReviewADeviationIsNotZeroWhereReadingsDiffer(t *testing.T) {
	r := reviewRig(t, "measure", "sine,1000,1.96,0,noise=0.0005")
	r.set(t, "meas.mean", "C1")
	row, _ := r.statRow(t, "CH1 Vmean", 30)
	if row.Min != row.Max && strings.HasPrefix(row.Sdev, "0.00") {
		t.Errorf("min %s, max %s, deviation %s", row.Min, row.Max, row.Sdev)
	}
}

// 9: another protocol lists none of the packets of the one before.
// TRLC-LINKS: REQ-SDS-293
func TestReviewAnotherProtocolStartsTheListOver(t *testing.T) {
	for _, running := range []bool{true, false} {
		t.Run(fmt.Sprintf("running %v", running), func(t *testing.T) {
			b := siggen.NewBank(2)
			if err := b.SetBus(siggen.Bus{Kind: "uart", Lines: map[string]int{"tx": 0}, Rate: 115200, Vpp: 3.3, Offset: 1.65, Opts: map[string]string{"data": "48692055"}}); err != nil {
				t.Fatal(err)
			}
			r := reviewRigOn(t, "bus", b)
			for _, row := range [][2]string{{"trig.edge", "C1 Fall"}, {"trig.level", "1.65V"}, {"bus.protocol", "UART"}, {"bus.source", "CH1"}, {"bus.baud", "115k2"}} {
				r.set(t, row[0], row[1])
			}
			lines := func() []wsview.BusLine { r.pc.OnFrame(r.last.Load()); return r.pc.HUD(2).UI.Bus.Lines }
			for end := time.Now().Add(20 * time.Second); len(lines()) == 0; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("no UART packets")
				}
			}
			if running {
				r.set(t, "bus.protocol", "I2C")
				r.frame(t)
			} else {
				r.m.SetRunning(false)
				time.Sleep(200 * time.Millisecond)
				r.set(t, "bus.protocol", "I2C")
			}
			time.Sleep(200 * time.Millisecond)
			if l := lines(); len(l) != 0 {
				t.Errorf("I2C lists %d packets of the UART, the first %q", len(l), l[0].Str)
			}
		})
	}
}

// 1: a mask the captures no longer fit is not one that counts: the row says
// what was changed and what to do, and counts again once that is put back.
// Another V/div or position (the mask is a shape in volts), the channel turned
// over and the trigger's place moved change neither.
// TRLC-LINKS: REQ-SDS-293
func TestReviewAMaskSaysWhyItDoesNotTest(t *testing.T) {
	r := reviewRig(t, "compare", "square,1000,3,0")
	r.pc.SetInverter(panel.Inverter2(&pairInvert{}))
	if res := r.pc.SheetAction("cmp.build_mask", "build"); !res.OK {
		t.Fatalf("build: %+v", res)
	}
	info := func() (string, string) {
		r.pc.OnFrame(r.last.Load())
		for _, row := range r.pc.HUD(2).UI.Cmp.Rows {
			if row.Name == "MASK" {
				return strings.ToLower(row.Info), strings.ToLower(row.Extra)
			}
		}
		t.Fatal("no MASK row")
		return "", ""
	}
	r.set(t, "cmp.mask", "Test")
	passes := func(what string) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			i, x := info()
			if !strings.Contains(i, "not testing") && strings.Contains(x, "pass") && !strings.Contains(x, "pass 0") {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: the mask does not test: %q %q", what, i, x)
			}
		}
	}
	passes("built")
	for _, x := range [][4]string{
		{"time.tdiv", "500us", "200us", "time/div"},
		{"trig.edge", "C1 Fall", "C1 Rise", "trigger"},
	} {
		r.set(t, x[0], x[1])
		r.frame(t)
		if i, extra := info(); !strings.Contains(i, "not testing: "+strings.ToLower(x[3])) || !strings.HasPrefix(extra, "build new") {
			t.Errorf("%s at %s: %q %q", x[0], x[1], i, extra)
		}
		r.set(t, x[0], x[2])
		r.frame(t)
		passes(x[0] + " put back")
	}
	for _, x := range [][2]string{{"ch1.vdiv", "2V"}, {"ch1.offset", "1V"}, {"ch1.invert", "On"}, {"time.trig_pos", "30"}} {
		r.set(t, x[0], x[1])
		r.frame(t)
		if i, extra := info(); strings.Contains(i, "not testing") || !strings.Contains(extra, "fail 0") {
			t.Errorf("%s at %s: %q %q", x[0], x[1], i, extra)
		}
	}
}

// pairInvert is the display invert of two channels.
type pairInvert struct {
	mu sync.Mutex
	on [2]bool
}

// TRLC-LINKS: REQ-SDS-293
func (p *pairInvert) Inverted() [2]bool { p.mu.Lock(); defer p.mu.Unlock(); return p.on }

// TRLC-LINKS: REQ-SDS-293
func (p *pairInvert) SetInverted(ch int, on bool) { p.mu.Lock(); defer p.mu.Unlock(); p.on[ch] = on }
