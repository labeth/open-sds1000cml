// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/webserver/wire"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000-board/usercal"
)

// describeUserCal names the stored responses in one line beside the zero and
// gain counts.
// TRLC-LINKS: REQ-SDS-294
func TestDescribeUserCal(t *testing.T) {
	if got := describeUserCal(nil, "user-cal-cml.json"); got != "none (the factory calibration and the built-in zero trim)" {
		t.Fatalf("nil: %q", got)
	}
	u, err := (*analog.UserCal)(nil).WithZeros(1, 0.01, -0.02)
	if err != nil {
		t.Fatal(err)
	}
	if u, err = u.WithGain(0, 1, 1.02); err != nil {
		t.Fatal(err)
	}
	if got := describeUserCal(u, "user-cal-cml.json"); got != "user-cal-cml.json: zeros at 1 V/div steps, gain factors at 1" {
		t.Fatalf("without responses: %q", got)
	}

	h := []float64{1, 1.01, 1.02, 0.98, 0.90, 0.80, 0.72, 0.65, 0.40, 0.38, 0.36, 0.34, 0.32, 0.30, 0.28, 0.26, 0.24, 0.22, 0.20, 0.18}
	u1, err := u.WithResponse(analog.ChannelResponse{Ch: 1, Probe: 10, DfHz: analog.ResponseDfHz, H: h, F3Hz: 72.8e6})
	if err != nil {
		t.Fatal(err)
	}
	got1 := describeUserCal(u1, "user-cal-cml.json")
	if strings.Contains(got1, "\n") {
		t.Fatalf("one response not one line: %q", got1)
	}
	for _, want := range []string{"zeros at 1", "gain factors at 1", "response CH1", "10x", "72.8 MHz"} {
		if !strings.Contains(got1, want) {
			t.Errorf("one response %q missing %q", got1, want)
		}
	}

	u2, err := u1.WithResponse(analog.ChannelResponse{Ch: 2, Probe: 1, DfHz: analog.ResponseDfHz, H: h, F3Hz: 0})
	if err != nil {
		t.Fatal(err)
	}
	got2 := describeUserCal(u2, "user-cal-cml.json")
	if strings.Contains(got2, "\n") {
		t.Fatalf("two responses not one line: %q", got2)
	}
	for _, want := range []string{"responses CH1", "CH2", "1x", "0..76 MHz"} {
		if !strings.Contains(got2, want) {
			t.Errorf("two responses %q missing %q", got2, want)
		}
	}
}

// fakeResponseScope implements usercal.Scope for end-to-end POST
// /api/usercal/response testing through the app's HTTP server.
type fakeResponseScope struct {
	mu   sync.Mutex
	rows map[string]string
	recs []usercal.RawRecord
	idx  int
}

// newFakeResponseScope builds a Scope serving synthetic 1 MHz 50 % square
// records through a 2-pole low-pass with corner fcHz.
// TRLC-LINKS: REQ-SDS-294
func newFakeResponseScope(count int, fcHz float64) *fakeResponseScope {
	const (
		n       = 8192
		sampleS = 1e-9 // 1 GS/s
		f0      = 1e6
		vpp     = 150.0
	)
	rng := rand.New(rand.NewPCG(11, 23))
	nyq := 0.5 / sampleS
	type harm struct {
		w, amp float64
		m      int
	}
	var harms []harm
	for m := 1; ; m += 2 {
		f := float64(m) * f0
		if f >= nyq*0.95 {
			break
		}
		u := f / fcHz
		h := 1.0 / (1.0 + u*u)
		harms = append(harms, harm{
			w:   2 * math.Pi * f * sampleS,
			amp: (2 * vpp / (math.Pi * float64(m))) * h,
			m:   m,
		})
	}
	recs := make([]usercal.RawRecord, count)
	for r := range count {
		phi0 := rng.Float64() * 2 * math.Pi
		samples := make([]float64, n)
		for i := range samples {
			samples[i] = 128 + rng.NormFloat64()*0.5
		}
		for _, hm := range harms {
			sinD, cosD := math.Sincos(hm.w)
			sinP, cosP := math.Sincos(float64(hm.m) * phi0)
			for i := range n {
				samples[i] += hm.amp * sinP
				cosP, sinP = cosP*cosD-sinP*sinD, sinP*cosD+cosP*sinD
			}
		}
		recs[r] = usercal.RawRecord{Seq: uint64(r + 1), Samples: samples, SampleS: sampleS, FullRate: true}
	}
	return &fakeResponseScope{
		rows: map[string]string{
			"ch1.on": "On", "ch2.on": "On",
			"ch1.probe": "10x", "ch2.probe": "1x",
			"ch1.vdiv": "1V", "ch2.vdiv": "1V",
			"ch1.offset": "0V", "ch2.offset": "0V",
			"ch1.coupling": "DC", "ch2.coupling": "DC",
			"time.tdiv": "500us", "trig.type": "Edge",
			"trig.edge": "C1 Rise", "trig.mode": "Auto", "acq.mode": "Normal",
		},
		recs: recs,
	}
}

// TRLC-LINKS: REQ-SDS-294
func (f *fakeResponseScope) Row(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[id], nil
}

// TRLC-LINKS: REQ-SDS-294
func (f *fakeResponseScope) SetRow(_ context.Context, id, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[id] = text
	return nil
}

// TRLC-LINKS: REQ-SDS-294
func (f *fakeResponseScope) SetValue(_ context.Context, id string, v float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[id] = "set"
	_ = v
	return nil
}

// TRLC-LINKS: REQ-SDS-294
func (f *fakeResponseScope) Record(context.Context) ([2][]uint8, [2]float64, [2]float64, error) {
	return [2][]uint8{{128}, {128}}, [2]float64{1.0 / 25, 1.0 / 25}, [2]float64{}, nil
}

// TRLC-LINKS: REQ-SDS-294
func (f *fakeResponseScope) RawRecord(_ context.Context, _ int, afterSeq uint64) (usercal.RawRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := f.recs[f.idx%len(f.recs)]
	f.idx++
	rec.Seq = afterSeq + 1
	return rec, nil
}

// GET /api/caps on the wired app follows user calibration loaded at start and
// live changes through PUT /api/usercal, POST /api/usercal/response and DELETE
// /api/usercal without a restart.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-294
func TestCapsFollowUserCalRoutes(t *testing.T) {
	origRecs, origSettle, origHold := usercal.ResponseRecords, usercal.ResponseSettle, usercal.ResultHold
	defer func() {
		usercal.ResponseRecords, usercal.ResponseSettle, usercal.ResultHold = origRecs, origSettle, origHold
	}()
	usercal.ResponseRecords = 8
	usercal.ResponseSettle = 0
	usercal.ResultHold = 5 * time.Millisecond

	otaDir := t.TempDir()
	// Pre-populate a response on CH1 so startUserCal loads it at start.
	h1 := []float64{1, 1.01, 1.03, 1.05, 0.99, 0.88, 0.76, 0.64, 0.40, 0.38, 0.36, 0.34, 0.32, 0.30, 0.28, 0.26, 0.24, 0.22, 0.20, 0.18}
	initial, err := (*analog.UserCal)(nil).WithResponse(analog.ChannelResponse{
		Ch: 1, Probe: 10, DfHz: analog.ResponseDfHz, H: h1, F3Hz: 74.0e6, SourceHz: 1e6,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := analog.SaveUserCal(filepath.Join(otaDir, analog.UserCalFile("cml")), initial); err != nil {
		t.Fatal(err)
	}

	fakeSc := newFakeResponseScope(10, 80e6) // -3 dB ≈ 51.5 MHz
	m := &sram{signal: func(uint32, float64) float64 { return 0 }}
	r := rigOn(t, m, nullBus{}, rigImages{m: m}, func(c *composition) {
		c.userCal = startUserCal(c.fe, otaDir)
		c.userCal.Scope = fakeSc
	})

	readCaps := func() (wire.Caps, map[string]any) {
		t.Helper()
		raw := r.get("/api/caps")
		var c wire.Caps
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatalf("decode caps: %v", err)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			t.Fatalf("decode caps map: %v", err)
		}
		return c, obj
	}
	req := func(method, path, body string) {
		t.Helper()
		var br io.Reader
		if body != "" {
			br = strings.NewReader(body)
		}
		rq, err := http.NewRequestWithContext(t.Context(), method, r.url+path, br)
		if err != nil {
			t.Fatal(err)
		}
		r.do(rq)
	}

	// 1. Loaded at start: CH1 response is published right away.
	c, _ := readCaps()
	if len(c.Vertical.Chain) != 1 || c.Vertical.Chain[0].Ch != 1 || c.Vertical.ChainF3Hz != 74.0e6 {
		t.Fatalf("at start: Chain=%+v ChainF3Hz=%g", c.Vertical.Chain, c.Vertical.ChainF3Hz)
	}
	genStart := c.Gen

	// 2. POST /api/usercal/response?ch=2 adds CH2 without restart; ChainF3Hz drops to CH2's ~51.5 MHz.
	r.post("/api/usercal/response?ch=2&comment=1x+spring", "")
	c, _ = readCaps()
	if len(c.Vertical.Chain) != 2 || c.Vertical.Chain[0].Ch != 1 || c.Vertical.Chain[1].Ch != 2 {
		t.Fatalf("after response CH2: Chain=%+v", c.Vertical.Chain)
	}
	if c.Vertical.Chain[1].Probe != 1 || c.Vertical.Chain[1].F3Hz < 48e6 || c.Vertical.Chain[1].F3Hz > 55e6 {
		t.Fatalf("after response CH2: CH2=%+v", c.Vertical.Chain[1])
	}
	if c.Vertical.ChainF3Hz != c.Vertical.Chain[1].F3Hz {
		t.Fatalf("after response CH2: ChainF3Hz=%g, want CH2's %g", c.Vertical.ChainF3Hz, c.Vertical.Chain[1].F3Hz)
	}
	if c.Gen <= genStart {
		t.Fatalf("after response CH2: caps_gen=%d, want > %d", c.Gen, genStart)
	}
	genResp := c.Gen

	// 3. PUT /api/usercal replaces the calibration with only CH1 at 40 MHz.
	putCal, err := (*analog.UserCal)(nil).WithResponse(analog.ChannelResponse{
		Ch: 1, Probe: 10, DfHz: analog.ResponseDfHz, H: h1, F3Hz: 40.0e6, SourceHz: 1e6,
	})
	if err != nil {
		t.Fatal(err)
	}
	putBody, err := json.Marshal(putCal)
	if err != nil {
		t.Fatal(err)
	}
	req(http.MethodPut, "/api/usercal", string(putBody))
	c, _ = readCaps()
	if len(c.Vertical.Chain) != 1 || c.Vertical.Chain[0].Ch != 1 || c.Vertical.ChainF3Hz != 40.0e6 {
		t.Fatalf("after PUT: Chain=%+v ChainF3Hz=%g", c.Vertical.Chain, c.Vertical.ChainF3Hz)
	}
	if c.Gen <= genResp {
		t.Fatalf("after PUT: caps_gen=%d, want > %d", c.Gen, genResp)
	}
	genPut := c.Gen

	// 4. DELETE /api/usercal clears chain and omits chain_f3_hz.
	req(http.MethodDelete, "/api/usercal", "")
	c, obj := readCaps()
	vert, _ := obj["vertical"].(map[string]any)
	if _, has := vert["chain"]; has {
		t.Fatalf("after DELETE: unexpected vertical.chain = %v", vert["chain"])
	}
	if _, has := vert["chain_f3_hz"]; has {
		t.Fatalf("after DELETE: unexpected vertical.chain_f3_hz = %v", vert["chain_f3_hz"])
	}
	if len(c.Vertical.Chain) != 0 || c.Vertical.ChainF3Hz != 0 || c.Gen <= genPut {
		t.Fatalf("after DELETE: Chain=%+v ChainF3Hz=%g gen=%d (was %d)", c.Vertical.Chain, c.Vertical.ChainF3Hz, c.Gen, genPut)
	}

	// Let the short ResultHold timer settle before rig cleanup cancels the app.
	time.Sleep(15 * time.Millisecond)
}
