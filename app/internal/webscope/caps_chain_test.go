// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/webserver"
	"github.com/labeth/open-dso-core/webserver/wire"
	"github.com/labeth/open-sds1000-board/analog"
)

// getCaps fetches GET /api/caps from h and returns both the decoded wire.Caps
// and the raw JSON object so omitted fields can be checked directly.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
func getCaps(t *testing.T, h http.Handler) (wire.Caps, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/caps", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/caps: status %d (%s)", rec.Code, rec.Body.String())
	}
	var c wire.Caps
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatalf("GET /api/caps: decode wire.Caps: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("GET /api/caps: decode raw map: %v", err)
	}
	return c, raw
}

// statusCapsGen reads caps_gen from GET /api/status.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
func statusCapsGen(t *testing.T, h http.Handler) uint64 {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/status: status %d (%s)", rec.Code, rec.Body.String())
	}
	var st struct {
		CapsGen uint64 `json:"caps_gen"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("GET /api/status: %v", err)
	}
	return st.CapsGen
}

// testChainResp builds a valid ChannelResponse for tests.
// TRLC-LINKS: REQ-SDS-294
func testChainResp(ch int, probe, f3Hz float64, h []float64) analog.ChannelResponse {
	return analog.ChannelResponse{
		Ch:       ch,
		Probe:    probe,
		DfHz:     analog.ResponseDfHz,
		H:        h,
		F3Hz:     f3Hz,
		SourceHz: 1e6,
	}
}

// Capabilities publish each channel's measured response table from the user
// calibration in force, omit chain and chain_f3_hz when none is stored, report
// the lowest positive f3_hz across published channels, and update live with
// caps_gen when the calibration changes without a restart.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
func TestCapsChainResponses(t *testing.T) {
	g := newGoldenEngine(goldenNative(31))
	fe := analog.New(remoteSPI{}, func(time.Duration) {}, nil)
	sc := New(g, fe, levelsFor(g, fe), nil, nil, WithBoard(cmlBoard(t, fe))).WithCaps()
	h := webserver.New(sc).Handler()

	// 1. No user calibration: neither chain nor chain_f3_hz appears in JSON.
	c, raw := getCaps(t, h)
	vert := jsonAt[map[string]any](t, raw, "vertical")
	if _, has := vert["chain"]; has {
		t.Fatalf("without calibration: unexpected vertical.chain = %v", vert["chain"])
	}
	if _, has := vert["chain_f3_hz"]; has {
		t.Fatalf("without calibration: unexpected vertical.chain_f3_hz = %v", vert["chain_f3_hz"])
	}
	if len(c.Vertical.Chain) != 0 || c.Vertical.ChainF3Hz != 0 {
		t.Fatalf("without calibration: Chain=%+v ChainF3Hz=%g", c.Vertical.Chain, c.Vertical.ChainF3Hz)
	}
	gen0 := c.Gen
	if sgen := statusCapsGen(t, h); sgen != gen0 {
		t.Fatalf("status caps_gen = %d, caps gen = %d", sgen, gen0)
	}

	// User calibration with gain only (no response): still omitted, gen unchanged.
	uGainOnly, err := (*analog.UserCal)(nil).WithGain(0, 1, 1.01)
	if err != nil {
		t.Fatal(err)
	}
	fe.SetUserCal(uGainOnly, nil, "user-cal-cml.json")
	c, raw = getCaps(t, h)
	vert = jsonAt[map[string]any](t, raw, "vertical")
	if _, has := vert["chain"]; has {
		t.Fatalf("gain-only calibration: unexpected vertical.chain = %v", vert["chain"])
	}
	if _, has := vert["chain_f3_hz"]; has {
		t.Fatalf("gain-only calibration: unexpected vertical.chain_f3_hz = %v", vert["chain_f3_hz"])
	}
	if c.Gen != gen0 {
		t.Fatalf("gain-only calibration changed caps_gen from %d to %d", gen0, c.Gen)
	}

	// 2. One channel (CH1): published with its table and f3_hz; caps_gen moves.
	h1 := []float64{1, 1.01, 1.05, 1.12, 1.08, 0.92, 0.78, 0.65, 0.40, 0.38, 0.36, 0.34, 0.32, 0.30, 0.28, 0.26, 0.24, 0.22, 0.20, 0.18}
	u1, err := uGainOnly.WithResponse(testChainResp(1, 10, 72.8e6, h1))
	if err != nil {
		t.Fatal(err)
	}
	fe.SetUserCal(u1, nil, "user-cal-cml.json")
	c, _ = getCaps(t, h)
	if len(c.Vertical.Chain) != 1 {
		t.Fatalf("one channel: got %d chain entries, want 1", len(c.Vertical.Chain))
	}
	got1 := c.Vertical.Chain[0]
	if got1.Ch != 1 || got1.Probe != 10 || got1.DfHz != analog.ResponseDfHz || got1.F3Hz != 72.8e6 || !slices.Equal(got1.H, h1) {
		t.Fatalf("one channel: got %+v", got1)
	}
	if c.Vertical.ChainF3Hz != 72.8e6 {
		t.Fatalf("one channel: ChainF3Hz = %g, want 72.8e6", c.Vertical.ChainF3Hz)
	}
	if c.Gen <= gen0 {
		t.Fatalf("one channel: caps_gen = %d, want > %d", c.Gen, gen0)
	}
	if sgen := statusCapsGen(t, h); sgen != c.Gen {
		t.Fatalf("one channel: status caps_gen = %d, caps gen = %d", sgen, c.Gen)
	}
	gen1 := c.Gen

	// 3. Two channels (CH1 and CH2): ordered CH1 then CH2, ChainF3Hz is the lowest > 0.
	h2 := []float64{1, 0.99, 0.96, 0.91, 0.85, 0.77, 0.69, 0.60, 0.40, 0.38, 0.36, 0.34, 0.32, 0.30, 0.28, 0.26, 0.24, 0.22, 0.20, 0.18}
	u2, err := u1.WithResponse(testChainResp(2, 1, 54.2e6, h2))
	if err != nil {
		t.Fatal(err)
	}
	fe.SetUserCal(u2, nil, "user-cal-cml.json")
	c, _ = getCaps(t, h)
	if len(c.Vertical.Chain) != 2 {
		t.Fatalf("two channels: got %d chain entries, want 2", len(c.Vertical.Chain))
	}
	if c.Vertical.Chain[0].Ch != 1 || c.Vertical.Chain[1].Ch != 2 {
		t.Fatalf("two channels: wrong order %+v", c.Vertical.Chain)
	}
	if !slices.Equal(c.Vertical.Chain[1].H, h2) || c.Vertical.Chain[1].Probe != 1 || c.Vertical.Chain[1].F3Hz != 54.2e6 {
		t.Fatalf("two channels: CH2 = %+v", c.Vertical.Chain[1])
	}
	if c.Vertical.ChainF3Hz != 54.2e6 {
		t.Fatalf("two channels: ChainF3Hz = %g, want 54.2e6 (lowest)", c.Vertical.ChainF3Hz)
	}
	if c.Gen <= gen1 {
		t.Fatalf("two channels: caps_gen = %d, want > %d", c.Gen, gen1)
	}
	gen2 := c.Gen

	// 4. F3Hz == 0 on one channel does not pull ChainF3Hz down to 0; both == 0 omits chain_f3_hz.
	hFlat := []float64{1, 0.99, 0.98, 0.97, 0.96, 0.95, 0.94, 0.93, 0.40, 0.38, 0.36, 0.34, 0.32, 0.30, 0.28, 0.26, 0.24, 0.22, 0.20, 0.18}
	uZeroOne, err := u2.WithResponse(testChainResp(1, 10, 0, hFlat))
	if err != nil {
		t.Fatal(err)
	}
	fe.SetUserCal(uZeroOne, nil, "user-cal-cml.json")
	c, _ = getCaps(t, h)
	if len(c.Vertical.Chain) != 2 || c.Vertical.ChainF3Hz != 54.2e6 {
		t.Fatalf("one f3=0: Chain=%d entries, ChainF3Hz=%g, want 54.2e6", len(c.Vertical.Chain), c.Vertical.ChainF3Hz)
	}
	uZeroBoth, err := uZeroOne.WithResponse(testChainResp(2, 1, 0, hFlat))
	if err != nil {
		t.Fatal(err)
	}
	fe.SetUserCal(uZeroBoth, nil, "user-cal-cml.json")
	c, raw = getCaps(t, h)
	vert = jsonAt[map[string]any](t, raw, "vertical")
	if len(c.Vertical.Chain) != 2 || c.Vertical.ChainF3Hz != 0 {
		t.Fatalf("both f3=0: Chain=%d entries, ChainF3Hz=%g, want 0", len(c.Vertical.Chain), c.Vertical.ChainF3Hz)
	}
	if _, has := vert["chain_f3_hz"]; has {
		t.Fatalf("both f3=0: expected chain_f3_hz omitted, got %v", vert["chain_f3_hz"])
	}
	gen3 := c.Gen
	if gen3 <= gen2 {
		t.Fatalf("updated responses: caps_gen = %d, want > %d", gen3, gen2)
	}

	// 5. Removing calibration at run time clears chain and chain_f3_hz and bumps caps_gen.
	fe.SetUserCal(nil, nil, "")
	c, raw = getCaps(t, h)
	vert = jsonAt[map[string]any](t, raw, "vertical")
	if _, has := vert["chain"]; has {
		t.Fatalf("after clear: unexpected vertical.chain = %v", vert["chain"])
	}
	if _, has := vert["chain_f3_hz"]; has {
		t.Fatalf("after clear: unexpected vertical.chain_f3_hz = %v", vert["chain_f3_hz"])
	}
	if c.Gen <= gen3 {
		t.Fatalf("after clear: caps_gen = %d, want > %d", c.Gen, gen3)
	}
	if sgen := statusCapsGen(t, h); sgen != c.Gen {
		t.Fatalf("after clear: status caps_gen = %d, caps gen = %d", sgen, c.Gen)
	}
}

// Concurrent calibration updates and GET /api/caps + GET /api/status requests
// stay consistent and race-free.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
func TestCapsChainConcurrentChanges(t *testing.T) {
	g := newGoldenEngine(goldenNative(31))
	fe := analog.New(remoteSPI{}, func(time.Duration) {}, nil)
	sc := New(g, fe, levelsFor(g, fe), nil, nil, WithBoard(cmlBoard(t, fe))).WithCaps()
	h := webserver.New(sc).Handler()

	h1 := []float64{1, 1.02, 1.04, 1.01, 0.95, 0.85, 0.72, 0.60, 0.40, 0.38, 0.36, 0.34, 0.32, 0.30, 0.28, 0.26, 0.24, 0.22, 0.20, 0.18}
	h2 := []float64{1, 0.98, 0.95, 0.90, 0.82, 0.74, 0.65, 0.55, 0.40, 0.38, 0.36, 0.34, 0.32, 0.30, 0.28, 0.26, 0.24, 0.22, 0.20, 0.18}
	u1, err := (*analog.UserCal)(nil).WithResponse(testChainResp(1, 10, 70e6, h1))
	if err != nil {
		t.Fatal(err)
	}
	u2, err := u1.WithResponse(testChainResp(2, 1, 50e6, h2))
	if err != nil {
		t.Fatal(err)
	}
	states := []*analog.UserCal{nil, u1, u2}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := range 120 {
			fe.SetUserCal(states[i%len(states)], nil, "user-cal-cml.json")
		}
	}()
	go func() {
		defer wg.Done()
		for range 120 {
			c, _ := getCaps(t, h)
			switch len(c.Vertical.Chain) {
			case 0:
				if c.Vertical.ChainF3Hz != 0 {
					t.Errorf("empty chain had ChainF3Hz = %g", c.Vertical.ChainF3Hz)
				}
			case 1:
				if c.Vertical.Chain[0].Ch != 1 || c.Vertical.ChainF3Hz != 70e6 {
					t.Errorf("one-channel snapshot inconsistent: %+v f3=%g", c.Vertical.Chain, c.Vertical.ChainF3Hz)
				}
			case 2:
				if c.Vertical.Chain[0].Ch != 1 || c.Vertical.Chain[1].Ch != 2 || c.Vertical.ChainF3Hz != 50e6 {
					t.Errorf("two-channel snapshot inconsistent: %+v f3=%g", c.Vertical.Chain, c.Vertical.ChainF3Hz)
				}
			default:
				t.Errorf("unexpected chain length %d", len(c.Vertical.Chain))
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 120 {
			if statusCapsGen(t, h) == 0 {
				t.Error("status caps_gen = 0")
			}
		}
	}()
	wg.Wait()
}
