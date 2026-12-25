// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// TestStatusInvertSource pins the server half of the display-level INVS
// plumbing: /api/status carries inv1/inv2 (exact wire names the page reads)
// from the wired invert source — the SCPI handler's shadow in production —
// and reports false/false when no source is wired (tests, no SCPI).
// TRLC-LINKS: REQ-SDS-164
func TestStatusInvertSource(t *testing.T) {
	fs := &fakeScope{stats: engine.Stats{Running: true}}
	s := newServer(fs, nil, nil, nil)

	get := func() (bool, bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/status", nil))
		// Decode with the page's wire names, so a JSON-tag change fails here.
		var rep struct {
			Inv1 bool `json:"inv1"`
			Inv2 bool `json:"inv2"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
			t.Fatalf("status decode: %v", err)
		}
		return rep.Inv1, rep.Inv2
	}

	if i1, i2 := get(); i1 || i2 {
		t.Fatalf("no invert source wired: got inv1=%v inv2=%v, want false/false", i1, i2)
	}

	inv := [2]bool{}
	s.SetInvertSource(func() [2]bool { return inv })
	if i1, i2 := get(); i1 || i2 {
		t.Fatalf("source OFF/OFF: got inv1=%v inv2=%v", i1, i2)
	}
	inv = [2]bool{true, false}
	if i1, i2 := get(); !i1 || i2 {
		t.Fatalf("source ON/OFF: got inv1=%v inv2=%v", i1, i2)
	}
	inv = [2]bool{false, true}
	if i1, i2 := get(); i1 || !i2 {
		t.Fatalf("source OFF/ON: got inv1=%v inv2=%v", i1, i2)
	}
}

// The level of the status document is the inverted trace's.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-098
func TestStatusLevelOfAnInvertedChannel(t *testing.T) {
	fs := &fakeScope{stats: engine.Stats{Running: true, TrigCode: 30000}}
	s := newServer(fs, nil, nil, nil)
	inv := [2]bool{}
	s.SetInvertSource(func() [2]bool { return inv })
	get := func() float64 {
		t.Helper()
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/status", nil))
		var rep struct {
			TrigVolts float64 `json:"trig_volts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		return rep.TrigVolts
	}
	up := get()
	inv[0] = true
	if v := get(); up <= 0 || v != -up {
		t.Errorf("C1 inverted: %g V, upright %g", v, up)
	}
	inv = [2]bool{false, true}
	if v := get(); v != up {
		t.Errorf("C2 inverted: C1's level %g V, was %g", v, up)
	}
}
