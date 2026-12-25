// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// TRLC-LINKS: REQ-SDS-162
func TestZoneMaskAPI(t *testing.T) {
	fs := &fakeScope{}
	s := newServer(fs, nil, nil, nil)
	mux := s.Handler()

	// zones install, in volts, a pair the wrong way round put right
	body := `[{"dt_lo_s":-1e-6,"dt_hi_s":2e-6,"v_lo":1.5,"v_hi":-0.5,"avoid":true,"ch":1},
	          {"dt_lo_s":0,"dt_hi_s":1e-6,"v_lo":0,"v_hi":0.2}]`
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/zones", strings.NewReader(body)))
	var rep map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep["ok"] != true || rep["zones"] != 2.0 {
		t.Fatalf("zones reply: %v", rep)
	}
	if len(fs.zones) != 2 || fs.zones[0].VLo != -.5 || fs.zones[0].VHi != 1.5 || fs.zones[0].Ch != 1 || !fs.zones[0].Avoid {
		t.Fatalf("zones: %+v", fs.zones)
	}

	// mask upload + clear
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/mask", strings.NewReader(`{"lo_b64":"Cgo=","hi_b64":"yMg=","win":2,"ch":0}`)))
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep["ok"] != true || fs.mask == nil || fs.mask.WinCols != 2 || fs.mask.Hi[1] != 200 {
		t.Fatalf("mask upload: %v %+v", rep, fs.mask)
	}
	// the scale the mask was built at goes with it: it is a shape in volts
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/mask", strings.NewReader(
		`{"lo_b64":"FBQ=","hi_b64":"3Nw=","win":2,"ch":0,"vpc":0.04,"off_v":1.5,"probe":10}`,
	)))
	if tk := fs.mask.Taken; fs.mask.Lo[0] != 20 || tk.Scale.PerCode != .04 || tk.Scale.OffsetV != 1.5 || tk.Scale.Zero != 128 || tk.Probe != 10 {
		t.Fatalf("the mask's scale: %s %+v", rr.Body, tk)
	}
	fs.SetMaskMode(1)
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/mask", strings.NewReader(`{"win":0}`)))
	if fs.mask != nil || fs.maskMode != 0 {
		t.Fatalf("empty mask must clear the mask and its test: mask %v, mode %d", fs.mask != nil, fs.maskMode)
	}
	// length mismatch rejected
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/mask", strings.NewReader(`{"lo_b64":"AQID","hi_b64":"BA==","win":3}`)))
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep["ok"] != false {
		t.Fatal("length mismatch must be rejected")
	}

	// maskfail gallery
	fs.maskRing = []engine.MaskFail{{C1: []uint8{1, 2, 3}, C2: []uint8{4, 5, 6}, Valid: 3, Seq: 42, FailCol: 7, FailCode: 99, AtNs: 1500000}}
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/maskfail?i=0", nil))
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep["ok"] != true || rep["seq"] != 42.0 || rep["fail_code"] != 99.0 {
		t.Fatalf("maskfail: %v", rep)
	}
	for _, ch := range []string{"c1", "c2"} {
		samples, ok := rep[ch].([]any)
		if !ok || len(samples) != 3 {
			t.Fatalf("gallery %s must be numeric samples, got %T", ch, rep[ch])
		}
		want := 1.0
		if ch == "c2" {
			want = 4
		}
		for i, value := range samples {
			if value != want+float64(i) {
				t.Fatalf("gallery %s: %v", ch, samples)
			}
		}
	}
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/maskfail?i=5", nil))
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep["ok"] != false {
		t.Fatal("out-of-range index must report no such failure")
	}

	// set verbs
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/set", strings.NewReader(`{"control":"zonemode","value":1}`)))
	if fs.zoneMode != 1 {
		t.Fatal("zonemode not applied")
	}
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/set", strings.NewReader(`{"control":"maskmode","value":2}`)))
	if fs.maskMode != 2 {
		t.Fatal("maskmode not applied")
	}
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/set", strings.NewReader(`{"control":"maskclear","value":0}`)))
	if !fs.maskCleared {
		t.Fatal("maskclear not applied")
	}
}

// TRLC-LINKS: REQ-SDS-014, REQ-SDS-162
func TestMaskFullSRAMRecord(t *testing.T) {
	const n = 1 << 20
	lo, hi := make([]uint8, n), make([]uint8, n)
	for i := range lo {
		lo[i] = 10
		hi[i] = 200
	}
	body, err := json.Marshal(map[string]any{"lo_b64": lo, "hi_b64": hi, "win": n, "ch": 0, "tdiv_s": .0002, "sample_s": 2e-9})
	if err != nil {
		t.Fatal(err)
	}
	fs := &fakeScope{}
	rr := httptest.NewRecorder()
	newServer(fs, nil, nil, nil).Handler().ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/mask", bytes.NewReader(body)))
	var rep map[string]any
	if err = json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep["ok"] != true || fs.mask == nil || fs.mask.WinCols != n || fs.mask.Lo[n-1] != 10 || fs.mask.Hi[n-1] != 200 || !fs.mask.FrameIdent || fs.mask.TdivS != .0002 || fs.mask.SampleS != 2e-9 {
		t.Fatalf("full SRAM mask rejected: %v", rep)
	}
}
