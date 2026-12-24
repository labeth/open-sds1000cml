// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/settings"
	"github.com/labeth/open-dso-core/siggen"
	"github.com/labeth/open-dso-core/webserver/wire"
	"github.com/labeth/open-sds1000cml/app/internal/board"
)

// Faults found on another scope over the same core, asked of this one.

// A channel switched off is not sampled: the page gets no line for it, and a
// reference stores none.
// TRLC-LINKS: REQ-SDS-293
func TestAnOffChannelIsNoLineAtZero(t *testing.T) {
	r := reviewRig(t, "compare", "square,1000,3,0")
	r.set(t, "ch2.on", "Off")
	f := r.frame(t)
	var w wire.Frame
	w.FromSample(f)
	for _, tr := range w.Traces {
		if tr.Ch == 1 {
			t.Errorf("the page is sent a line of C2, which is off")
		}
	}
	if res := r.pc.SheetAction("cmp.store_a", "store"); !res.OK {
		t.Fatalf("store: %+v", res)
	}
	if ref := r.pc.RefView()[0]; len(ref.Ch[0]) == 0 || ref.Ch[1] != nil {
		t.Errorf("the reference holds %d points of C1 and %d of C2, which is off", len(ref.Ch[0]), len(ref.Ch[1]))
	}
}

// Equivalent time is taken where the board has it, and refused with the reason
// where it has none.
// TRLC-LINKS: REQ-SDS-293
func TestEquivalentTimeIsHadOrRefused(t *testing.T) {
	r := reviewRig(t, "scope", "square,1e6,3,0")
	r.set(t, "time.tdiv", "10ns")
	res := r.pc.SheetSet("acq.ets", 1.0, "")
	r.frame(t)
	p := r.planned(t)
	t.Logf("set %+v, staged %v, planned factor %d", res, r.m.State().ETS, p.ETSFactor)
	if res.OK && p.ETSFactor <= 1 {
		t.Errorf("taken, and the board samples in real time")
	}
	if !res.OK && res.Error == "" {
		t.Errorf("refused without a reason")
	}
}

// A pulse, slope or video trigger runs with the condition set for it, whatever
// is set after it: the type, its limits, the level, the V/div or the source.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-011
func TestAQualifiedTriggerKeepsItsCondition(t *testing.T) {
	r := reviewRig(t, "scope", "square,1000,3,1.5")
	r.set(t, "trig.level", "1.5V")
	for _, q := range []struct{ typ, when string }{{"Pulse", "trig.pulse_when"}, {"Slope", "trig.slope_when"}, {"Video", ""}} {
		placed := func(when string) {
			t.Helper()
			st := r.m.State()
			c := st.Trigger.Active()
			if st.Trigger.Type.String() != strings.ToLower(q.typ) || !c.Placed ||
				q.typ == "Pulse" && st.Qual.PulseCond != 1 || q.typ == "Slope" && st.Qual.SlopeCond != 1 {
				t.Errorf("%s, %s: the condition set does not run: %s, placed %v, %+v", q.typ, when, st.Trigger.Type, c.Placed, st.Qual)
			}
		}
		r.set(t, "trig.type", q.typ)
		if q.when != "" {
			r.set(t, q.when, "< min")
		}
		placed("chosen")
		r.set(t, "trig.type", "Edge")
		r.set(t, "trig.type", q.typ)
		placed("edge and back")
		r.set(t, "ch1.vdiv", "2V")
		placed("V/div changed")
		r.set(t, "ch1.vdiv", "1V")
		r.set(t, "trig.edge", "C2 Fall")
		placed("source changed")
		r.set(t, "trig.edge", "C1 Rise")
		r.set(t, "trig.level", "2V")
		placed("level set")
		r.pc.RemoteKnob("triglevel", 1, 1, true)
		r.pc.RemoteKnob("triglevel", -1, 1, true)
		placed("level turned")
		if v, ok := r.c.levels.TrigLevel(0); !ok || v < 1.9 || v > 2.1 {
			t.Errorf("%s: the level is %g V", q.typ, v)
		}
		r.set(t, "trig.type", "Edge")
		if v := r.m.State().Trigger.LevelV(); v < 1.9 || v > 2.1 {
			t.Errorf("edge after %s: the level is %g V", q.typ, v)
		}
		r.set(t, "trig.level", "1.5V")
	}
}

// A pulse trigger has one level: volts, or a share of the swing, which reads in
// volts where the board has it and is a share again after the settings file.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-011, REQ-SDS-089
func TestThePulseTriggerHasOneLevel(t *testing.T) {
	r := reviewRig(t, "scope", "square,1000,3,1.5")
	r.set(t, "trig.level", "2V")
	r.set(t, "trig.type", "Pulse")
	r.frame(t)
	near := func(when string, want float64) {
		t.Helper()
		got := math.NaN()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if got, _ = r.c.levels.TrigLevel(0); math.Abs(got-want) < .15 {
				break
			}
		}
		if row, ok := r.value(t, "trig.level").(float64); !(math.Abs(got-want) < .15) || !ok || math.Abs(row-want) > .15 {
			t.Errorf("%s: the level is %g V, the row has %v, not %g V", when, got, r.value(t, "trig.level"), want)
		}
	}
	near("at 2 V", 2)
	x := board.SettingsExtension{Levels: r.c.levels}
	var kept, share settings.Trigger
	x.CollectTrigger(&kept)
	r.set(t, "trig.pulse_level", "80%")
	near("80 % of 0 to 3 V", 2.4)
	x.CollectTrigger(&share)
	word := r.c.levels.SaveTrigLevel()
	r.c.levels.SetTrigLevel(1, 0)
	near("at 1 V", 1)
	r.c.levels.RestoreTrigLevel(word)
	near("the share put back", 2.4)
	if !kept.LevelOwn || share.LevelOwn {
		t.Errorf("the settings file has the volts as own %v and the share as own %v", kept.LevelOwn, share.LevelOwn)
	}
	x.ApplyTrigger(kept)
	near("the volts recalled", 2)
	x.ApplyTrigger(share)
	near("the share recalled", 2.4)
}

// value is sheet row id's value.
// TRLC-LINKS: REQ-SDS-293
func (r liveRig) value(t *testing.T, id string) any {
	t.Helper()
	for _, tab := range r.pc.Sheets().Tabs {
		for _, row := range tab.Rows {
			if row.ID == id {
				return row.Value
			}
		}
	}
	t.Fatalf("no row %s", id)
	return nil
}

// With C2 off, Auto names a CAN line on C1.
// TRLC-LINKS: REQ-SDS-293
func TestAutoNamesACANLineOnOneChannel(t *testing.T) {
	for _, tdiv := range []string{"5us", "50us", "200us", "500us", "1ms"} {
		b := siggen.NewBank(2)
		if err := b.SetMany(map[int]string{0: "can,5e5,3.3,1.65,data=deadbeef", 1: "dc,0,0,0"}); err != nil {
			t.Fatal(err)
		}
		r := reviewRigOn(t, "bus", b)
		r.set(t, "trig.level", "1.65V")
		r.set(t, "ch2.on", "Off")
		r.set(t, "time.tdiv", tdiv)
		r.frame(t)
		start := time.Now()
		r.set(t, "bus.protocol", "Auto")
		notice := ""
		for end := time.Now().Add(60 * time.Second); time.Now().Before(end) && !strings.HasPrefix(notice, "AUTO: "); time.Sleep(5 * time.Millisecond) {
			notice = r.pc.PanelStatus().Notice
		}
		t.Logf("from %s/div, %.2f s: %q", tdiv, time.Since(start).Seconds(), notice)
		if got := r.text(t, "bus.protocol"); !strings.HasPrefix(got, "CAN") {
			t.Errorf("from %s/div, a 500 kbit/s CAN line is named %s: %q", tdiv, got, notice)
		}
	}
}
