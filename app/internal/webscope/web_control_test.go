// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/uimodel/panel"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// TRLC-LINKS: REQ-SDS-162
func TestSetVerbs(t *testing.T) {
	fs := &fakeScope{}
	s := newServer(fs, nil, nil, nil)

	if out := post(t, s, "run", 0); out["ok"] != true || fs.running == nil || *fs.running {
		t.Fatalf("run 0: %v running=%v", out, fs.running)
	}
	if out := post(t, s, "norm", 1); out["ok"] != true || fs.norm == nil || !*fs.norm {
		t.Fatalf("norm 1: %v", out)
	}
	if out := post(t, s, "tdiv", 500e-6); out["ok"] != true || fs.tdiv == nil {
		t.Fatalf("tdiv: %v", out)
	}
	if out := post(t, s, "tdiv", 7e-3); out["ok"] != false {
		t.Fatalf("off-ladder tdiv accepted: %v", out)
	}
	if out := post(t, s, "triglevelcode", 30000); out["applied"] != 30000.0 {
		t.Fatalf("triglevelcode: %v", out)
	}
	if out := post(t, s, "trigslope", 0); out["ok"] != true || fs.slope == nil || *fs.slope {
		t.Fatalf("trigslope: %v", out)
	}
	if out := post(t, s, "trigsource", 1); out["ok"] != true || fs.source == nil || *fs.source != 1 {
		t.Fatalf("trigsource: %v", out)
	}
	// a channel is a field of its own, never part of a control's name
	for _, c := range []string{"bogus", "vdiv1", "coupling2"} {
		if out := post(t, s, c, 1); out["ok"] != false || out["err"] != "unknown control" {
			t.Fatalf("unknown control %s: %v", c, out)
		}
	}
}

// TRLC-LINKS: REQ-SDS-162
func TestVerticalVerbs(t *testing.T) {
	fs := &fakeScope{}
	fa := &fakeAnalog{}
	s := newServer(fs, fa, nil, nil)

	if out := postCh(t, s, "vdiv", 0, 0.1); out["ok"] != true || !fa.set || fa.ch != 0 || fa.idx != 5 {
		t.Fatalf("vdiv C1 100mV: %v fa=%+v", out, fa)
	}
	if out := postCh(t, s, "vdiv", 1, 2.0); out["ok"] != true || fa.ch != 1 || fa.idx != 9 {
		t.Fatalf("vdiv C2 2V: %v fa=%+v", out, fa)
	}
	if out := postCh(t, s, "vdiv", 0, 0.003); out["ok"] != false {
		t.Fatalf("off-ladder vdiv accepted: %v", out)
	}
	// With a front end present, offsets route through fe.SetOffset (which
	// re-anchors on V/div changes), not the engine directly.
	if out := postCh(t, s, "offset", 0, 1.0); out["ok"] != true || fa.offCh != 0 || fa.offVolts != 1.0 {
		t.Fatalf("offset1 1V: %v fa=%+v", out, fa)
	}
	if out := postCh(t, s, "offset", 1, -0.5); out["ok"] != true || fa.offCh != 1 || fa.offVolts != -0.5 {
		t.Fatalf("offset2 -0.5V: %v fa=%+v", out, fa)
	}
	if out := postCh(t, s, "offset", 0, 50); out["ok"] != false {
		t.Fatalf("offset 50V accepted: %v", out)
	}

	// Without a front end, vdiv verbs must fail cleanly.
	s2 := newServer(fs, nil, nil, nil)
	if out := postCh(t, s2, "vdiv", 0, 0.1); out["ok"] != false {
		t.Fatalf("vdiv without front end accepted: %v", out)
	}
}

// TRLC-LINKS: REQ-SDS-162
func TestProbeAttenuation(t *testing.T) {
	// code 30496 ≈ +1 V trigger level on source C1.
	fs := &fakeScope{stats: engine.Stats{TrigCode: 30496, TrigSource: 0}}
	fa := &fakeAnalog{}
	s := newServer(fs, fa, nil, nil)

	// a factor below 1 has no scale; one the page's buttons lack is as good as from SCPI.
	if out := postCh(t, s, "probe", 0, 0.5); out["ok"] != false {
		t.Fatalf("probe 0.5× accepted: %v", out)
	}
	if out := postCh(t, s, "probe", 0, 20); out["ok"] != true || fa.probe[0] != 20 {
		t.Fatalf("probe 20×: %v fa=%+v", out, fa)
	}
	postCh(t, s, "probe", 0, 1)
	_, base := s.vertScales() // both channels ×1
	tv1 := jsonAt[float64](t, getStatus(t, s), "trig_volts")

	if out := postCh(t, s, "probe", 0, 10); out["ok"] != true || fa.probe[0] != 10 {
		t.Fatalf("probe1 10×: %v fa=%+v", out, fa)
	}
	if out := postCh(t, s, "probe", 1, 100); out["ok"] != true || fa.probe[1] != 100 {
		t.Fatalf("probe2 100×: %v fa=%+v", out, fa)
	}

	// vertScales multiplies each channel's volts-per-code by its probe factor.
	_, vpc := s.vertScales()
	if math.Abs(vpc[0]-base[0]*10) > 1e-12 {
		t.Fatalf("vpc[0] not ×10: base %v got %v", base[0], vpc[0])
	}
	if math.Abs(vpc[1]-base[1]*100) > 1e-12 {
		t.Fatalf("vpc[1] not ×100: base %v got %v", base[1], vpc[1])
	}

	// Status echoes the factors and scales the trigger-level readout by the
	// trigger source's (C1) probe.
	rep := getStatus(t, s)
	if rep["probe1"] != 10.0 || rep["probe2"] != 100.0 {
		t.Fatalf("status probes = %v / %v", rep["probe1"], rep["probe2"])
	}
	if tv10 := jsonAt[float64](t, rep, "trig_volts"); math.Abs(tv10-tv1*10) > 1e-9 {
		t.Fatalf("trig_volts not ×10: base %v got %v", tv1, tv10)
	}
}

// TRLC-LINKS: REQ-SDS-162
func TestCouplingVerbs(t *testing.T) {
	fs := &fakeScope{}
	fa := &fakeAnalog{}
	s := newServer(fs, fa, nil, nil)

	if out := postCh(t, s, "coupling", 0, 2); out["ok"] != true || fa.cpl[0] != 2 {
		t.Fatalf("coupling1 GND: %v fa=%+v", out, fa)
	}
	if out := postCh(t, s, "coupling", 1, 1); out["ok"] != true || fa.cpl[1] != 1 {
		t.Fatalf("coupling2 AC: %v fa=%+v", out, fa)
	}
	if out := postCh(t, s, "coupling", 0, 5); out["ok"] != false {
		t.Fatalf("bad coupling accepted: %v", out)
	}
	rep := getStatus(t, s)
	if rep["cpl1"] != 2.0 || rep["cpl2"] != 1.0 {
		t.Fatalf("status couplings = %v / %v", rep["cpl1"], rep["cpl2"])
	}
}

// TRLC-LINKS: REQ-SDS-163
func TestACCouplingRemovesDC(t *testing.T) {
	const N = 512
	// A DC-offset square-ish signal: mean well above centre.
	c1 := make([]uint8, N)
	for i := range c1 {
		if i%2 == 0 {
			c1[i] = 210
		} else {
			c1[i] = 190
		}
	}
	fs := &fakeScope{frameGen: func() *sample.Frame {
		return &sample.Frame{
			Seq:       3,
			WinPoints: N,
			TriggerAt: N / 2,
			SampleS:   800e-9,
			Snapshot:  sample.Settings{TdivS: 500e-6, DisplayedS: 500e-6},
			Traces:    []sample.Trace{{Codes8: c1, Valid: N}, {Ch: 1, Codes8: c1, Valid: N}},
		}
	}}
	fa := &fakeAnalog{}
	s := newServer(fs, fa, nil, nil)

	// DC-coupled: mean sits ~72 codes above centre → nonzero Vmean.
	dc := refReply(s, screenCols, false, 0).M1
	if dc == nil || math.Abs(dc.Vmean) < 1e-6 {
		t.Fatalf("DC-coupled vmean unexpectedly ~0: %+v", dc)
	}
	// AC-coupled: software DC-block centres the record → Vmean ≈ 0, Vpp intact.
	postCh(t, s, "coupling", 0, 1) // AC
	ac := refReply(s, screenCols, false, 0).M1
	if ac == nil || math.Abs(ac.Vmean) > math.Abs(dc.Vmean)*0.1 {
		t.Fatalf("AC vmean not removed: dc=%+v ac=%+v", dc, ac)
	}
	if math.Abs(ac.Vpp-dc.Vpp) > dc.Vpp*0.2 {
		t.Fatalf("AC changed vpp too much: dc=%v ac=%v", dc.Vpp, ac.Vpp)
	}
}

// TRLC-LINKS: REQ-SDS-162
func TestHoldoffVerb(t *testing.T) {
	fs := &fakeScope{}
	s := newServer(fs, nil, nil, nil)
	if out := post(t, s, "holdoff", 0.25); out["ok"] != true || out["applied"] != 0.25 {
		t.Fatalf("holdoff: %v", out)
	}
	if fs.holdoff != 0.25 {
		t.Fatalf("scope holdoff = %v, want 0.25", fs.holdoff)
	}
}

// TRLC-LINKS: REQ-SDS-162
func TestQualifierAndAcqVerbs(t *testing.T) {
	fs := &fakeScope{}
	s := newServer(fs, nil, nil, nil)

	if out := post(t, s, "trigtype", 2); out["ok"] != true || fs.lastCall()[0] != "trigtype" {
		t.Fatalf("trigtype: %v", out)
	}
	if out := post(t, s, "acqmode", 1); out["ok"] != true || fs.lastCall()[1] != 1 {
		t.Fatalf("acqmode: %v", out)
	}
	if out := post(t, s, "avgcount", 64); out["ok"] != true || fs.lastCall()[1] != 64 {
		t.Fatalf("avgcount: %v", out)
	}
	if out := post(t, s, "eres", 15); out["ok"] != true || fs.lastCall()[1] != 15 {
		t.Fatalf("eres: %v", out)
	}

	// Param verbs carry named fields.
	body, _ := json.Marshal(map[string]any{"control": "pulseparams", "lvl": 0.4, "min": 100.0, "max": 500.0, "cond": 3})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/set", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	last := fs.lastCall()
	if last[0] != "pulse" {
		t.Fatalf("pulseparams not dispatched: %v", last)
	}
	args := jsonAt[[]any](t, last[1])
	if args[0] != 0.4 || args[1] != 100.0 || args[2] != 500.0 || args[3] != 3 {
		t.Fatalf("pulseparams args: %v", args)
	}
}

// The /api/bode endpoint (hBode) JSON contract had no Go coverage.
// TRLC-LINKS: REQ-SDS-162
func TestBodeEndpoint(t *testing.T) {
	fs := &fakeScope{bodePts: []engine.BodePoint{
		{FreqHz: 1e6, GainDB: -6, PhaseDeg: -45},
		{FreqHz: 2e6, GainDB: -12, PhaseDeg: -90},
	}}
	s := newServer(fs, nil, nil, nil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/bode", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var rep struct {
		OK    bool      `json:"ok"`
		N     int       `json:"n"`
		Freq  []float64 `json:"freq"`
		Gain  []float64 `json:"gain_db"`
		Phase []float64 `json:"phase_deg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("bad JSON: %v\n%s", err, rec.Body.Bytes())
	}
	if !rep.OK || rep.N != 2 {
		t.Fatalf("ok=%v n=%d, want true/2", rep.OK, rep.N)
	}
	if len(rep.Freq) != 2 || rep.Freq[0] != 1e6 || rep.Freq[1] != 2e6 {
		t.Errorf("freq = %v", rep.Freq)
	}
	if rep.Gain[1] != -12 || rep.Phase[0] != -45 {
		t.Errorf("gain/phase mismatch: %v %v", rep.Gain, rep.Phase)
	}
	// empty curve → n:0, valid arrays (not null-crash)
	s2 := newServer(&fakeScope{}, nil, nil, nil)
	rec2 := httptest.NewRecorder()
	s2.Handler().ServeHTTP(rec2, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/bode", nil))
	var rep2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &rep2); err != nil {
		t.Fatalf("empty bode bad JSON: %v", err)
	}
	if jsonAt[float64](t, rep2, "n") != 0 {
		t.Errorf("empty bode n = %v, want 0", rep2["n"])
	}
}

// TRLC-LINKS: REQ-SDS-162
func (f *fakeAnalog) TrigVolts(code uint16, srcCh int) float64 {
	return (31437 - float64(code)) / 911 * f.ProbeFactor(srcCh) // fold probe like the real front end
}

// TRLC-LINKS: REQ-SDS-162
func (f *fakeAnalog) TrigCalActive(_ int) (float64, float64) { return 31437, 911 }

// TRLC-LINKS: REQ-SDS-204
func TestRunToggleAfterSingleCapture(t *testing.T) {
	fs := &fakeScope{}
	s := newServer(fs, nil, nil, nil)
	// The device has completed a single capture; a browser may still show running.
	fs.stats.Running = false
	out := post(t, s, "runtoggle", 0)
	if out["ok"] != true || out["applied"] != float64(1) || !fs.stats.Running {
		t.Fatalf("resume completed single: %v", out)
	}
	out = post(t, s, "runtoggle", 0)
	if out["ok"] != true || out["applied"] != float64(0) || fs.stats.Running {
		t.Fatalf("stop running acquisition: %v", out)
	}
}

// fakeRefs is a panel with references (the web's /api/refs).
type fakeRefs struct{ fuzzPanel }

// TRLC-LINKS: REQ-SDS-204
func (*fakeRefs) RefsExport() [2]panel.RefExport {
	return [2]panel.RefExport{{Has: true, Show: true, Cols: 3, C1: []int{1, 2, 3}, Vdiv: panel.ChanValues{1, 1}, TdivS: 1e-3, PosFrac: .5}}
}

// GET /api/refs serves the scope's references as numbers (a []uint8 would be
// base64 in JSON), and says so when the server has no panel.
// TRLC-LINKS: REQ-SDS-138, REQ-SDS-218
func TestRefsEndpoint(t *testing.T) {
	s := newServer(&fakeScope{}, nil, &fakeRefs{}, nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/refs", nil))
	var got struct {
		OK   bool              `json:"ok"`
		Refs [2]map[string]any `json:"refs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.OK || got.Refs[0]["has"] != true || fmt.Sprint(got.Refs[0]["c1"]) != "[1 2 3]" || got.Refs[1]["has"] != false {
		t.Fatalf("refs %s (%v)", rec.Body.String(), err)
	}
	rec = httptest.NewRecorder()
	newServer(&fakeScope{}, nil, nil, nil).Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/refs", nil))
	if !strings.Contains(rec.Body.String(), `"ok":false`) {
		t.Fatalf("no panel: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/refs", nil))
	if rec.Code != 405 {
		t.Fatalf("PUT: %d", rec.Code)
	}
}

// actingRefs is a panel whose references a page changes (POST /api/refs).
type actingRefs struct {
	fakeRefs
	got []string
}

// TRLC-LINKS: REQ-SDS-227
func (p *actingRefs) RefAction(slot int, op string) panel.SetResult {
	p.got = append(p.got, fmt.Sprint(slot, op))
	return panel.SetResult{OK: op != "clear", Error: map[bool]string{true: "reference A is empty"}[op == "clear"]}
}

// POST /api/refs changes the scope's slot and answers with both slots after
// it; a bad slot is refused before the scope sees it.
// TRLC-LINKS: REQ-SDS-227
func TestRefsEndpointChangesTheScopes(t *testing.T) {
	p := &actingRefs{}
	h := newServer(&fakeScope{}, nil, p, nil).Handler()
	post := func(body string) map[string]any {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/refs", strings.NewReader(body)))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v", rec.Body.String(), err)
		}
		return out
	}
	if out := post(`{"slot":"B","op":"store"}`); out["ok"] != true || out["refs"] == nil {
		t.Fatalf("store B: %v", out)
	}
	if out := post(`{"slot":"A","op":"clear"}`); out["ok"] != false || out["error"] != "reference A is empty" {
		t.Fatalf("a refused clear: %v", out)
	}
	if out := post(`{"slot":"C","op":"store"}`); out["ok"] != false {
		t.Fatalf("slot C: %v", out)
	}
	if fmt.Sprint(p.got) != "[1store 0clear]" {
		t.Fatalf("the scope saw %v", p.got)
	}
}

// autoPanel records the workspace a page's AUTO names.
type autoPanel struct {
	fuzzPanel
	forWs  []string
	button []string
}

// TRLC-LINKS: REQ-SDS-226
func (p *autoPanel) InjectAutoFor(ws string) bool {
	p.forWs = append(p.forWs, ws)
	return ws != "nowhere"
}

// TRLC-LINKS: REQ-SDS-226
func (p *autoPanel) InjectButton(name string) bool { p.button = append(p.button, name); return true }

// AUTO with the page's workspace runs that workspace's AUTO on the scope;
// without one it is the AUTO key (the LCD's workspace).
// TRLC-LINKS: REQ-SDS-226
func TestPanelAutoForThePagesWorkspace(t *testing.T) {
	p := &autoPanel{}
	h := newServer(&fakeScope{}, nil, p, nil).Handler()
	post := func(body string) string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/panel", strings.NewReader(body)))
		return strings.TrimSpace(rec.Body.String())
	}
	if got := post(`{"button":"auto","for":"bus"}`); got != `{"ok":true}` {
		t.Fatalf("AUTO for BUS: %s", got)
	}
	if got := post(`{"button":"auto","for":"nowhere"}`); got != `{"ok":false}` {
		t.Fatalf("AUTO for an unknown workspace: %s", got)
	}
	post(`{"button":"auto"}`)
	if fmt.Sprint(p.forWs) != "[bus nowhere]" || fmt.Sprint(p.button) != "[auto]" {
		t.Fatalf("AUTO for %v, keys %v", p.forWs, p.button)
	}
}

// switchAnalog is a front end whose channels switch.
// TRLC-LINKS: REQ-SDS-293
type switchAnalog struct {
	fakeAnalog
	on [2]bool
}

// TRLC-LINKS: REQ-SDS-293
func (f *switchAnalog) ChannelOn(ch int) bool { return f.on[ch] }

// TRLC-LINKS: REQ-SDS-293
func (f *switchAnalog) SetChannelOn(ch int, on bool) { f.on[ch] = on }

// The page's CH switch turns the scope's channel, and the status says which
// channels are on, so a channel switched at the scope shows on the page; a
// front end that does not switch says nothing of it.
// TRLC-LINKS: REQ-SDS-162, REQ-SDS-293
func TestChannelSwitchedFromThePage(t *testing.T) {
	fe := &switchAnalog{on: [2]bool{true, true}}
	s := newServer(&fakeScope{}, fe, nil, nil)
	if _, r := httpCall(t, s, "POST", "/api/set", `{"control":"on","ch":1,"value":0}`); r["ok"] != true || fe.on != [2]bool{true, false} {
		t.Fatalf("CH2 off: %v, the channels on %v", r, fe.on)
	}
	if _, st := httpCall(t, s, "GET", "/api/status", nil); st["on1"] != true || st["on2"] != false {
		t.Errorf("the status says CH1 on %v, CH2 on %v", st["on1"], st["on2"])
	}
	plain := newServer(&fakeScope{}, &fakeAnalog{}, nil, nil)
	if _, r := httpCall(t, plain, "POST", "/api/set", `{"control":"on","ch":1,"value":0}`); r["ok"] == true {
		t.Errorf("a front end that does not switch took it: %v", r)
	}
	if _, st := httpCall(t, plain, "GET", "/api/status", nil); st["on1"] != nil {
		t.Errorf("its status says CH1 on %v", st["on1"])
	}
}

// A trigger level dragged past the comparator's ends stops there, as with the knob and
// over SCPI; the page sends the code it works out, which may be any number.
// TRLC-LINKS: REQ-SDS-098, REQ-SDS-162
func TestTheTriggerLevelStopsAtItsEnds(t *testing.T) {
	fs := &fakeScope{}
	s := newServer(fs, nil, nil, nil)
	for v, want := range map[float64]float64{-1359: engine.TrigCodeMin, 0: engine.TrigCodeMin, 66055: engine.TrigCodeMax, 1e12: engine.TrigCodeMax, 30000: 30000} {
		if out := post(t, s, "triglevelcode", v); out["ok"] != true || out["applied"] != want {
			t.Errorf("%g: %v, want %g", v, out, want)
		}
	}
}

// A number no setting has is refused, where another setting was made and the number
// answered as applied.
// TRLC-LINKS: REQ-SDS-162
func TestNumbersNoSettingHasAreRefused(t *testing.T) {
	fs := &fakeScope{}
	s := newServer(fs, nil, nil, nil)
	for _, c := range []struct {
		name string
		bad  []float64
		good []float64
	}{
		{"acqmode", []float64{-1, 1.5, 4, 99}, []float64{0, 3}},
		{"trigsource", []float64{-1, .5, 2}, []float64{0, 1}},
		{"trigpos", []float64{-.1, 5}, []float64{0, 1, .5}},
	} {
		for _, v := range c.bad {
			if out := post(t, s, c.name, v); out["ok"] == true || out["err"] == "" {
				t.Errorf("%s %g: %v", c.name, v, out)
			}
		}
		for _, v := range c.good {
			if out := post(t, s, c.name, v); out["ok"] != true {
				t.Errorf("%s %g: %v", c.name, v, out)
			}
		}
	}
}

// dcAnalog is a front end of 25 codes a volt.
type dcAnalog struct{ fakeAnalog }

// TRLC-LINKS: REQ-SDS-164
func (*dcAnalog) DCVolts(_ int, mean float64) float64 { return (mean - 128) / 25 }

// The status's DC readings are of samples, not of minima and maxima, and of the signal
// at the probe tip as its trace shows it.
// TRLC-LINKS: REQ-SDS-164
func TestTheStatusDCIsTheTraces(t *testing.T) {
	codes := make([]uint8, 100)
	for i := range codes {
		codes[i] = 153
	}
	f := &sample.Frame{SampleS: 1e-6, WinPoints: 100, Traces: []sample.Trace{{Codes8: codes, Valid: 100}, {Ch: 1, Codes8: codes, Valid: 100}}}
	fs := &fakeScope{frame: f}
	fe := &dcAnalog{fakeAnalog{probe: [2]float64{1, 1}}}
	inv := [2]bool{}
	s := newServer(fs, fe, nil, nil)
	s.SetInvertSource(func() [2]bool { return inv })
	one := jsonAt[float64](t, getStatus(t, s), "dc1_v")
	if one == 0 {
		t.Fatal("no reading")
	}
	fe.SetProbe(0, 10)
	if got := jsonAt[float64](t, getStatus(t, s), "dc1_v"); math.Abs(got-10*one) > 1e-9 {
		t.Errorf("with a 10x probe %g, at 1x %g", got, one)
	}
	inv[0] = true
	if got := jsonAt[float64](t, getStatus(t, s), "dc1_v"); math.Abs(got+10*one) > 1e-9 {
		t.Errorf("inverted %g, upright %g", got, 10*one)
	}
	f.Content = sample.PeakPairs
	if got := jsonAt[float64](t, getStatus(t, s), "dc1_v"); got != 0 {
		t.Errorf("minima and maxima read %g V DC", got)
	}
}
