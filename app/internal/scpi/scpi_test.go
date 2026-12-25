// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	inst "github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000cml/app/internal/board"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// fakeScope is a truthful mini-instrument: every setter updates the stats
// snapshot the way the real engine eventually would, so set→query
// round-trips can be asserted exactly.
// TRLC-LINKS: REQ-SDS-024
type fakeScope struct {
	unusedControls
	stats engine.Stats
	frame *sample.Frame
	calls []string
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) Snapshot() engine.Stats { return f.stats }

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) WithFrame(fn func(*sample.Frame)) { fn(asPublished(f.frame)) }

// asPublished gives frame f's traces the format the engine's frames state,
// where a test left it out: 8-bit codes at 25 a division.
// TRLC-LINKS: REQ-SDS-024
func asPublished(f *sample.Frame) *sample.Frame {
	if f == nil {
		return nil
	}
	for i := range f.Traces {
		if t := &f.Traces[i]; t.Format.Storage == 0 {
			t.Format = engine.CodeFormat
			if t.CodesPerDiv == 0 {
				t.CodesPerDiv = engine.CodesPerDiv
			}
		}
	}
	return f
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetRunning(on bool) {
	f.calls = append(f.calls, "run")
	f.stats.Running, f.stats.Single = on, false // RUN or STOP cancels a single, as the engine
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetNorm(on bool) {
	f.calls = append(f.calls, "norm")
	f.stats.Norm = on
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetSingle() {
	f.calls = append(f.calls, "single")
	f.stats.Single, f.stats.Running, f.stats.Norm = true, true, true // armed, as the engine
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetTrigPosFrac(v float64) {
	f.calls = append(f.calls, "trigpos")
	f.stats.TrigPosFrac = v
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) ForceTrigger() { f.calls = append(f.calls, "force") }

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetTdiv(t float64) (inst.Timebase, bool) {
	f.calls = append(f.calls, "tdiv")
	b, ok := engine.PlanTdiv(t)
	if ok {
		f.stats.TdivS = b.TdivS
	}
	return b.Timebase(), ok
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetTrigLevelCode(c uint16) uint16 {
	f.calls = append(f.calls, "trlv")
	// Mirror the real engine: codes clamp to the operational window and the
	// CLAMPED code is returned (TRLV? must reflect the effective level).
	if c < engine.TrigCodeMin {
		c = engine.TrigCodeMin
	}
	if c > engine.TrigCodeMax {
		c = engine.TrigCodeMax
	}
	f.stats.TrigCode = c
	return c
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetTrigSlope(r bool) {
	f.calls = append(f.calls, "slope")
	f.stats.TrigRising = r
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetTrigSource(ch int) {
	f.calls = append(f.calls, "src")
	f.stats.TrigSource = ch
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetOffsetDAC(ch int, c uint16) {
	f.calls = append(f.calls, "ofst")
	if ch == 0 {
		f.stats.OffC1 = c
	} else {
		f.stats.OffC2 = c
	}
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetAcqMode(m int) {
	f.calls = append(f.calls, "acq")
	f.stats.AcqMode = m
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeScope) SetAvgCount(n int) {
	f.calls = append(f.calls, "avg")
	f.stats.AvgCount = n
}

// fakeFE is a truthful vertical front end: SetVdiv tracks the detent index
// and SetOffset stages the DAC code into the scope stats exactly like the
// real analog front end does through the engine.
// TRLC-LINKS: REQ-SDS-024
type fakeFE struct {
	fs    *fakeScope
	idx   [2]int
	cpl   [2]int
	probe [2]float64
	trim  [2]float64 // the gain trim; 0: none
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) SetVdivV(ch int, v float64) error {
	idx, ok := analog.PlanVdiv(v)
	if !ok {
		return errors.New("not a ladder step")
	}
	f.idx[ch] = idx
	return nil
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) VdivV(ch int) float64 { return analog.Detents[f.idx[ch]].VdivV }

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) RangeV(ch int) float64 { return analog.Vdiv(f.idx[ch]) * f.Trim(ch) }

// TRLC-LINKS: REQ-SDS-016
func (f *fakeFE) Trim(ch int) float64 {
	if f.trim[ch] == 0 {
		return 1
	}
	return f.trim[ch]
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) Snapshot() ([2]int, bool) { return f.idx, true }

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) SetProbe(ch int, x float64) { f.probe[ch] = x }

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) SetCoupling(ch, mode int) error { f.cpl[ch] = mode; return nil }

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) OffsetVolts(ch int, code uint16) float64 {
	return analog.OffsetVolts(ch, code)
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) SetOffset(ch int, volts float64) uint16 {
	code := analog.OffsetCode(ch, volts)
	f.fs.SetOffsetDAC(ch, code)
	return code
}

// fakeDisplay is a truthful device-display double (the panel controller's
// scpi.Display surface): plain state the XYDS/PESU/MENU handlers read+write.
// TRLC-LINKS: REQ-SDS-024
type fakeDisplay struct {
	xy, persist, menu bool
}

// TRLC-LINKS: REQ-SDS-024
func (d *fakeDisplay) ViewXY() bool { return d.xy }

// TRLC-LINKS: REQ-SDS-024
func (d *fakeDisplay) SetViewXY(on bool) { d.xy = on }

// TRLC-LINKS: REQ-SDS-024
func (d *fakeDisplay) PersistOn() bool { return d.persist }

// TRLC-LINKS: REQ-SDS-024
func (d *fakeDisplay) SetPersist(on bool) { d.persist = on }

// TRLC-LINKS: REQ-SDS-024
func (d *fakeDisplay) MenuOpen() bool { return d.menu }

// TRLC-LINKS: REQ-SDS-024
func (d *fakeDisplay) SetMenuOpen(on bool) { d.menu = on }

// TRLC-LINKS: REQ-SDS-024
func newH(tb testing.TB) (*Handler, *fakeScope) {
	tb.Helper()
	f := &sample.Frame{
		WinPoints: 2048,
		Seq:       3,
		SampleS:   800e-9,
		TriggerAt: -1,
		Traces:    []sample.Trace{{Codes8: make([]uint8, 2048), Valid: 2048}, {Ch: 1, Codes8: make([]uint8, 2048), Valid: 2048}},
	}
	for i := range f.Codes8(0) {
		f.Codes8(0)[i] = uint8(i % 200)
	}
	fs := &fakeScope{
		stats: engine.Stats{Running: true, TdivS: 500e-6, AvgCount: 16, TrigRising: true, TrigPosFrac: .5},
		frame: f,
	}
	return New(fs, nil, board.New(fs, nil), nil, nil, tb.Logf), fs
}

// newHFE is newH plus a truthful fake front end (VDIV/OFST round-trips) and a
// fake display (XYDS/PESU/MENU round-trips).
// TRLC-LINKS: REQ-SDS-024
func newHFE(tb testing.TB) (*Handler, *fakeScope, *fakeFE) {
	tb.Helper()
	h, fs := newH(tb)
	fe := &fakeFE{fs: fs, probe: [2]float64{1, 1}}
	h.fe, h.lv = fe, board.New(fs, fe)
	h.disp = &fakeDisplay{}
	return h, fs, fe
}

// TRLC-LINKS: REQ-SDS-024
func do(t *testing.T, h *Handler, cmd string) string {
	t.Helper()
	return string(h.HandleLine([]byte(cmd + "\n")))
}

// TRLC-LINKS: REQ-SDS-024
func TestIDN(t *testing.T) {
	h, _ := newH(t)
	got := do(t, h, "*IDN?")
	parts := strings.Split(strings.TrimSpace(got), ",")
	if len(parts) != 4 || parts[0] != "Siglent" || parts[1] != "SDS1102CML+" {
		t.Fatalf("*IDN? = %q", got)
	}
}

// TRLC-LINKS: REQ-SDS-024
func TestReplyFormats(t *testing.T) {
	h, _ := newH(t)
	// TDIV: %.2E + LOWER-case s, header echoed.
	if got := do(t, h, "TDIV?"); got != "TDIV 5.00E-04s\n" {
		t.Fatalf("TDIV? = %q", got)
	}
	// SARA: SI-prefix exception. 1/800ns = 1.25 MSa.
	if got := do(t, h, "SARA?"); got != "SARA 1.25MSa\n" {
		t.Fatalf("SARA? = %q", got)
	}
	if got := do(t, h, "SANU? C1"); got != "SANU 2048\n" {
		t.Fatalf("SANU? = %q", got)
	}
	// CHDR OFF strips the header.
	do(t, h, "CHDR OFF")
	if got := do(t, h, "TDIV?"); got != "5.00E-04s\n" {
		t.Fatalf("TDIV? with CHDR OFF = %q", got)
	}
}

// TRLC-LINKS: REQ-SDS-024
func TestErrorTokens(t *testing.T) {
	h, _ := newH(t)
	if got := do(t, h, "BOGUS?"); got != "Undefined header\n" {
		t.Fatalf("unknown = %q", got)
	}
	if got := do(t, h, "C9:VDIV?"); got != "Header suffix out of range\n" {
		t.Fatalf("C9 = %q", got)
	}
	if got := do(t, h, "TDIV 3.3E-3"); got != "Data out of range\n" {
		t.Fatalf("off-ladder tdiv = %q", got)
	}
}

// TRLC-LINKS: REQ-SDS-024
func TestSettersSilent(t *testing.T) {
	h, fs := newH(t)
	if got := do(t, h, "TDIV 1E-3"); got != "" {
		t.Fatalf("setter replied %q", got)
	}
	if got := do(t, h, "TRMD NORM"); got != "" {
		t.Fatalf("TRMD replied %q", got)
	}
	if got := do(t, h, "TRLV 1.0"); got != "" {
		t.Fatalf("TRLV replied %q", got)
	}
	want := []string{"tdiv", "norm", "run", "trlv"}
	if strings.Join(fs.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v", fs.calls)
	}
}

// TRLC-LINKS: REQ-SDS-024
func TestCompoundLine(t *testing.T) {
	h, _ := newH(t)
	got := do(t, h, "CHDR?;TDIV?")
	if got != "CHDR SHORT\nTDIV 5.00E-04s\n" {
		t.Fatalf("compound = %q", got)
	}
}

// TRLC-LINKS: REQ-SDS-024
func TestWFSUAndDAT2(t *testing.T) {
	h, _ := newH(t)
	do(t, h, "WFSU SP,4,NP,100,FP,8")
	if got := do(t, h, "WFSU?"); got != "WFSU SP,4,NP,100,FP,8,SN,0\n" {
		t.Fatalf("WFSU? = %q", got)
	}
	out := h.HandleLine([]byte("C1:WF? DAT2\n"))
	head := "C1:WF ALL,#9000000100"
	if !bytes.HasPrefix(out, []byte(head)) {
		t.Fatalf("DAT2 header = %q", out[:24])
	}
	payload := out[len(head) : len(head)+100]
	// Sample i comes from FP + i·SP = 8, 12, 16... of (i%200).
	for i := range 100 {
		if payload[i] != uint8((8+i*4)%200)^0x80 { // signed about 128
			t.Fatalf("payload[%d] = %d", i, payload[i])
		}
	}
	if out[len(out)-1] != '\n' {
		t.Fatal("missing trailing newline")
	}

	// FP beyond the record: reject, never crash (factory bug).
	do(t, h, "WFSU SP,1,NP,0,FP,3000")
	if got := do(t, h, "C1:WF? DAT2"); got != "Data out of range\n" {
		t.Fatalf("FP beyond record = %q", got)
	}
}

// TRLC-LINKS: REQ-SDS-024
func TestWavedesc(t *testing.T) {
	h, fs := newH(t)
	out := h.HandleLine([]byte("C1:WF? DESC\n"))
	head := "C1:WF ALL,#9000000346"
	if !bytes.HasPrefix(out, []byte(head)) {
		t.Fatalf("DESC header = %q", out[:24])
	}
	d := out[len(head) : len(head)+346]
	if string(d[0:8]) != "WAVEDESC" || string(d[16:19]) != "DSO" {
		t.Fatal("names")
	}
	if binary.LittleEndian.Uint16(d[34:]) != 1 {
		t.Fatal("COMM_ORDER")
	}
	if int32(binary.LittleEndian.Uint32(d[116:])) != 2048 {
		t.Fatal("WAVE_ARRAY_COUNT")
	}
	gain := math.Float32frombits(binary.LittleEndian.Uint32(d[156:]))
	if math.Abs(float64(gain)-1.0/25) > 1e-9 { // 1 V/div default / 25 codes per div (spec 11 §4)
		t.Fatalf("VERTICAL_GAIN = %v", gain)
	}
	hi := math.Float32frombits(binary.LittleEndian.Uint32(d[176:]))
	if math.Abs(float64(hi)-800e-9) > 1e-12 { // float32 precision
		t.Fatalf("HORIZ_INTERVAL = %v", hi)
	}
	ho := math.Float64frombits(binary.LittleEndian.Uint64(d[180:]))
	if math.Abs(ho-(-2048*800e-9/2)) > 1e-12 {
		t.Fatalf("HORIZ_OFFSET = %v", ho)
	}
	// A triggered frame places t=0 at its exact trigger sample.
	fs.frame.TriggerAt = 500.25
	out = h.HandleLine([]byte("C1:WF? DESC\n"))
	d = out[len(head) : len(head)+346]
	if ho := math.Float64frombits(binary.LittleEndian.Uint64(d[180:])); math.Abs(ho-(-500.25*800e-9)) > 1e-12 {
		t.Fatalf("triggered HORIZ_OFFSET = %v", ho)
	}
}

// ofstRoundTrip is the expected OFST? value after OFST <v>: the set stages
// the DAC code, the query inverts it — same quantizer both ways.
// TRLC-LINKS: REQ-SDS-024
func ofstRoundTrip(ch int, v float64) string {
	code := analog.OffsetCode(ch, v)
	w := 0.0
	if code != 0 {
		w = analog.OffsetVolts(ch, code)
	}
	return sciV(w)
}

// TestSetNeverLies is the automation-correctness contract over the settable
// command surface (spec 11 §3.3/§3.4): every set either round-trips through
// its query, or returns an explicit §3.4 error token — NEVER a silent
// success that the query then contradicts.
// TRLC-LINKS: REQ-SDS-024
func TestSetNeverLies(t *testing.T) {
	cases := []struct {
		set     string
		setWant string // "" = silent success; otherwise the exact error line
		query   string
		want    string // exact query reply (CHDR SHORT grammar)
	}{
		// The four formerly-lying stubs.
		{"C1:UNIT A", "Data out of range\n", "C1:UNIT?", "C1:UNIT V\n"},
		{"C2:UNIT V", "", "C2:UNIT?", "C2:UNIT V\n"},
		{"C1:UNIT W", "Command header error\n", "C1:UNIT?", "C1:UNIT V\n"},
		{"C1:SKEW 100NS", "Data out of range\n", "C1:SKEW?", "C1:SKEW 0.00E+00s\n"},
		{"C2:SKEW 0NS", "", "C2:SKEW?", "C2:SKEW 0.00E+00s\n"},
		{"C1:SKEW ABC", "Command header error\n", "C1:SKEW?", "C1:SKEW 0.00E+00s\n"},
		{"C1:INVS ON", "", "C1:INVS?", "C1:INVS ON\n"},
		{"C1:INVS OFF", "", "C1:INVS?", "C1:INVS OFF\n"},
		{"C2:INVS 1", "Command header error\n", "C2:INVS?", "C2:INVS OFF\n"},
		{"C1:BWL OFF", "", "C1:BWL?", "C1:BWL OFF\n"},
		{"C1:BWL ON", "Data out of range\n", "C1:BWL?", "C1:BWL OFF\n"},
		{"C2:BWL X", "Command header error\n", "C2:BWL?", "C2:BWL OFF\n"},
		// Same bug class: trigger coupling is fixed DC on this build.
		{"TRCP DC", "", "TRCP?", "TRCP DC\n"},
		{"TRCP AC", "Data out of range\n", "TRCP?", "TRCP DC\n"},
		{"TRCP JUNK", "Command header error\n", "TRCP?", "TRCP DC\n"},
		// TRSE: C1/C2 are the only routable sources (spec 05 §6 — EXT has no
		// software path). A real-but-unroutable vendor source errors and the
		// source stays put; a garbage token is a grammar error.
		{"TRSE EDGE,SR,EX,HT,OFF", "Data out of range\n", "TRSE?", "TRSE EDGE,SR,C1,HT,OFF\n"},
		{"TRSE EDGE,SR,LINE,HT,OFF", "Data out of range\n", "TRSE?", "TRSE EDGE,SR,C1,HT,OFF\n"},
		{"TRSE EDGE,SR,BOGUS,HT,OFF", "Command header error\n", "TRSE?", "TRSE EDGE,SR,C1,HT,OFF\n"},
		// CPL: only the couplings the hardware has (A1M/D1M/GND — 1 MΩ only);
		// the 50 Ω vendor forms error, garbage no longer echoes back.
		{"C2:CPL GND", "", "C2:CPL?", "C2:CPL GND\n"},
		{"C1:CPL A50", "Data out of range\n", "C1:CPL?", "C1:CPL D1M\n"},
		{"C1:CPL D50", "Data out of range\n", "C1:CPL?", "C1:CPL D1M\n"},
		{"C1:CPL GARBAGE", "Command header error\n", "C1:CPL?", "C1:CPL D1M\n"},
		// TRLV: the query reflects the CLAMPED effective level, never a
		// request past the code range ((31437−1)/911, (31437−65535)/911 …
		// measured global fit).
		{"TRLV 100", "", "TRLV?", "TRLV 3.45E+01V\n"},
		{"TRLV -100", "", "TRLV?", "TRLV -3.74E+01V\n"},
		{"TRLV 5E-4", "", "TRLV?", "TRLV 0.00E+00V\n"}, // quantized to code 31437 = 0 V
		// Display commands: XYDS/PESU/MENU wire to the REAL panel state
		// (fakeDisplay here); GRDS/INTS/BUZZ are fixed truths (BWL rule).
		{"XYDS ON", "", "XYDS?", "XYDS ON\n"},
		{"XYDS OFF", "", "XYDS?", "XYDS OFF\n"},
		{"XYDS MAYBE", "Command header error\n", "XYDS?", "XYDS OFF\n"},
		{"PESU INFINITE", "", "PESU?", "PESU INFINITE\n"},
		{"PESU OFF", "", "PESU?", "PESU OFF\n"},
		{"PESU 2", "Data out of range\n", "PESU?", "PESU OFF\n"},
		{"PESU FOREVER", "Command header error\n", "PESU?", "PESU OFF\n"},
		{"MENU ON", "", "MENU?", "MENU ON\n"},
		{"MENU OFF", "", "MENU?", "MENU OFF\n"},
		{"GRDS FULL", "", "GRDS?", "GRDS FULL\n"},
		{"GRDS OFF", "Data out of range\n", "GRDS?", "GRDS FULL\n"},
		{"GRDS X", "Command header error\n", "GRDS?", "GRDS FULL\n"},
		{"INTS GRID,100,TRACE,100", "", "INTS?", "INTS GRID,100,TRACE,100\n"},
		{"INTS TRACE,100", "", "INTS?", "INTS GRID,100,TRACE,100\n"},
		{"INTS GRID,50,TRACE,80", "Data out of range\n", "INTS?", "INTS GRID,100,TRACE,100\n"},
		{"INTS GRID,100,TRACE", "Command header error\n", "INTS?", "INTS GRID,100,TRACE,100\n"},
		{"BUZZ OFF", "", "BUZZ?", "BUZZ OFF\n"},
		{"BUZZ ON", "Data out of range\n", "BUZZ?", "BUZZ OFF\n"},
		// The rest of the settable surface with query forms.
		{"CHDR SHORT", "", "CHDR?", "CHDR SHORT\n"},
		{"TDIV 1E-3", "", "TDIV?", "TDIV 1.00E-03s\n"},
		{"TRDL 2E-6", "", "TRDL?", "TRDL 2.00E-06s\n"},
		{"TRMD NORM", "", "TRMD?", "TRMD NORM\n"},
		{"TRLV 0.5", "", "TRLV?", "TRLV 4.99E-01V\n"},
		{"TRSL NEG", "", "TRSL?", "TRSL NEG\n"},
		{"TRSE EDGE,SR,C2,HT,OFF", "", "TRSE?", "TRSE EDGE,SR,C2,HT,OFF\n"},
		{"ACQW AVERAGE", "", "ACQW?", "ACQW AVERAGE\n"},
		{"ACQW PEAK_DETECT", "", "ACQW?", "ACQW PEAK_DETECT\n"},
		{"AVGA 64", "", "AVGA?", "AVGA 64\n"},
		{"WFSU SP,4,NP,100,FP,8", "", "WFSU?", "WFSU SP,4,NP,100,FP,8,SN,0\n"},
		{"C1:VDIV 0.5", "", "C1:VDIV?", "C1:VDIV 5.00E-01V\n"},
		{"C2:VDIV 0.02", "", "C2:VDIV?", "C2:VDIV 2.00E-02V\n"},
		{"C1:OFST 1.0", "", "C1:OFST?", "C1:OFST " + ofstRoundTrip(0, 1.0) + "\n"},
		{"C1:CPL A1M", "", "C1:CPL?", "C1:CPL A1M\n"},
		{"C1:ATTN 10", "", "C1:ATTN?", "C1:ATTN 10\n"},
		{"C1:TRA OFF", "", "C1:TRA?", "C1:TRA OFF\n"},
	}
	for _, c := range cases {
		t.Run(c.set, func(t *testing.T) {
			h, _, _ := newHFE(t)
			if got := do(t, h, c.set); got != c.setWant {
				t.Fatalf("set %q replied %q, want %q", c.set, got, c.setWant)
			}
			if got := do(t, h, c.query); got != c.want {
				t.Fatalf("after %q, %q = %q, want %q", c.set, c.query, got, c.want)
			}
		})
	}
}

// Per-channel shadows must not leak across channels.
// TRLC-LINKS: REQ-SDS-024
func TestChannelShadowIndependence(t *testing.T) {
	h, _, _ := newHFE(t)
	do(t, h, "C1:INVS ON;C1:UNIT A;C1:SKEW 5NS")
	got := do(t, h, "C2:INVS?;C2:UNIT?;C2:SKEW?")
	if got != "C2:INVS OFF\nC2:UNIT V\nC2:SKEW 0.00E+00s\n" {
		t.Fatalf("C2 shadows leaked: %q", got)
	}
}

// *RST is Default Setup: the new channel shadows return to power-on state.
// TRLC-LINKS: REQ-SDS-024
func TestRSTResetsChannelShadows(t *testing.T) {
	h, _ := newH(t)
	do(t, h, "C1:INVS ON;C1:UNIT A;C1:SKEW 5NS")
	do(t, h, "*RST")
	got := do(t, h, "C1:INVS?;C1:UNIT?;C1:SKEW?")
	if got != "C1:INVS OFF\nC1:UNIT V\nC1:SKEW 0.00E+00s\n" {
		t.Fatalf("*RST left shadows: %q", got)
	}
}

// *RST also restores the pre-existing tra/cpl/attn shadows to the power-on
// state (TRA ON, D1M, ×1 — the New() defaults), pushes the coupling/probe
// reset through the front end, and returns the display to Y-T/persist-off —
// so the post-reset queries describe the real instrument.
// TRLC-LINKS: REQ-SDS-024
func TestRSTResetsTraCplAttn(t *testing.T) {
	h, _, fe := newHFE(t)
	do(t, h, "C1:TRA OFF;C2:TRA OFF;C1:CPL A1M;C2:CPL GND;C1:ATTN 100;C2:ATTN 10")
	do(t, h, "XYDS ON;PESU INFINITE")
	do(t, h, "*RST")
	got := do(t, h, "C1:TRA?;C2:TRA?;C1:CPL?;C2:CPL?;C1:ATTN?;C2:ATTN?;XYDS?;PESU?")
	want := "C1:TRA ON\nC2:TRA ON\nC1:CPL D1M\nC2:CPL D1M\nC1:ATTN 1\nC2:ATTN 1\nXYDS OFF\nPESU OFF\n"
	if got != want {
		t.Fatalf("*RST left shadows:\n got %q\nwant %q", got, want)
	}
	// The front end really was reset, not just the bookkeeping.
	if fe.cpl != [2]int{analog.CplDC, analog.CplDC} {
		t.Fatalf("*RST left front-end coupling %v", fe.cpl)
	}
	if fe.probe != [2]float64{1, 1} {
		t.Fatalf("*RST left probe factors %v", fe.probe)
	}
}

// Without a panel (disp == nil) the display commands degrade to the BWL rule:
// the fixed state round-trips, anything else errors — never a silent no-op.
// TRLC-LINKS: REQ-SDS-024
func TestDisplayStubsWithoutPanel(t *testing.T) {
	h, _ := newH(t)
	for _, c := range []struct{ cmd, want string }{
		{"XYDS OFF", ""},
		{"XYDS ON", "Data out of range\n"},
		{"XYDS?", "XYDS OFF\n"},
		{"PESU OFF", ""},
		{"PESU INFINITE", "Data out of range\n"},
		{"PESU?", "PESU OFF\n"},
		{"MENU OFF", ""},
		{"MENU ON", "Data out of range\n"},
		{"MENU?", "MENU OFF\n"},
	} {
		if got := do(t, h, c.cmd); got != c.want {
			t.Fatalf("%q = %q, want %q", c.cmd, got, c.want)
		}
	}
}

// Inverted() is the render surface's view of the INVS shadow (the web status
// snapshot and the LCD HUD read it) — it must track sets and *RST exactly.
// TRLC-LINKS: REQ-SDS-024
func TestInvertedSnapshot(t *testing.T) {
	h, _ := newH(t)
	if h.Inverted() != [2]bool{} {
		t.Fatal("power-on invert state not OFF/OFF")
	}
	do(t, h, "C1:INVS ON")
	if h.Inverted() != [2]bool{true, false} {
		t.Fatalf("after C1:INVS ON: %v", h.Inverted())
	}
	do(t, h, "C2:INVS ON;C1:INVS OFF")
	if h.Inverted() != [2]bool{false, true} {
		t.Fatalf("after C2 ON / C1 OFF: %v", h.Inverted())
	}
	do(t, h, "C1:INVS ON;*RST")
	if h.Inverted() != [2]bool{} {
		t.Fatalf("*RST left invert: %v", h.Inverted())
	}
}

// TRLC-LINKS: REQ-SDS-024
func TestRollRescale(t *testing.T) {
	h, fs := newH(t)
	fs.frame.Traces[0].CodesPerDiv, fs.frame.Traces[1].CodesPerDiv = engine.RollCodesPerDiv, engine.RollCodesPerDiv
	// Roll codes are HALF-scale: a +25 roll deviation is +50 deep codes.
	for i := range fs.frame.Codes8(0) {
		fs.frame.Codes8(0)[i] = 153 // +25 from centre → deep +50 → 178
	}
	do(t, h, "WFSU SP,1,NP,4,FP,0")
	out := h.HandleLine([]byte("C1:WF? DAT2\n"))
	head := "C1:WF ALL,#9000000004"
	payload := out[len(head) : len(head)+4]
	if int8(payload[0]) != 50 {
		t.Fatalf("roll rescale: %d, want +50 (deviation doubled)", int8(payload[0]))
	}
	// Clamp: a +100 roll deviation would be +200 deep → clamp to 255.
	for i := range fs.frame.Codes8(0) {
		fs.frame.Codes8(0)[i] = 228
	}
	out = h.HandleLine([]byte("C1:WF? DAT2\n"))
	if int8(out[len(head)]) != 127 {
		t.Fatalf("roll rescale clamp: %d, want +127", int8(out[len(head)]))
	}
}

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) TrigCode(volts float64, _ int) float64 { return 31437 - 911*volts }

// TRLC-LINKS: REQ-SDS-024
func (f *fakeFE) TrigVolts(code uint16, _ int) float64 { return (31437 - float64(code)) / 911 }

// TRLC-LINKS: REQ-SDS-024
func TestTRLVQueryFollowsLevelSetElsewhere(t *testing.T) {
	h, fs, _ := newHFE(t)
	// The panel or web UI moves the trigger to 1.65 V on C2 without SCPI.
	fs.stats.TrigSource = 1
	fs.stats.TrigCode = 29934 // 31437 − 911·1.65
	got := do(t, h, "TRLV?")
	if got != "TRLV 1.65E+00V\n" {
		t.Fatalf("TRLV? = %q, want the live 1.65 V", got)
	}
}

// TRLC-LINKS: REQ-SDS-021, REQ-SDS-024
func TestPAVAMeasuresPublishedFrame(t *testing.T) {
	h, fs := newH(t)
	// 1 V/div default (25 codes/div): a 1 MHz square between codes 103 and
	// 153 at 2 ns/sample is 2 V of amplitude.
	n := 5000
	c := make([]uint8, n)
	for i := range c {
		c[i] = 103
		if (i/250)%2 == 1 {
			c[i] = 153
		}
	}
	fs.frame = &sample.Frame{Seq: 1, SampleS: 2e-9, Traces: []sample.Trace{{Valid: n, Codes8: c}, {Ch: 1, Valid: n, Codes8: c}}}
	if got := do(t, h, "C1:PAVA? AMPL"); got != "C1:PAVA AMPL,2.000000E+00V\n" {
		t.Fatalf("AMPL = %q", got)
	}
	if got := do(t, h, "C1:PAVA? FREQ"); got != "C1:PAVA FREQ,1.000000E+06Hz\n" {
		t.Fatalf("FREQ = %q", got)
	}
	if got := do(t, h, "C1:PAVA? NOPE"); got != "Command header error\n" {
		t.Fatalf("unknown parameter = %q", got)
	}
	fs.frame.Content = sample.PeakPairs // timing at bucket resolution; edges inside a bucket are unknown
	if got := do(t, h, "C1:PAVA? FREQ"); got != "C1:PAVA FREQ,1.000000E+06Hz\n" {
		t.Fatalf("peak-detect FREQ = %q", got)
	}
	if got := do(t, h, "C1:PAVA? RISE"); got != "C1:PAVA RISE,****\n" {
		t.Fatalf("peak-detect RISE = %q", got)
	}
	if got := do(t, h, "C1:PAVA? PKPK"); !strings.HasPrefix(got, "C1:PAVA PKPK,2.0") {
		t.Fatalf("peak-detect PKPK = %q", got)
	}
}

// TRLC-LINKS: REQ-SDS-021, REQ-SDS-024
func TestPAVAZoomedDetentUsesAnalogRange(t *testing.T) {
	h, fs, fe := newHFE(t)
	// Detent 0 is 2 mV/div, a ×5 display zoom of the 10 mV analog range: a
	// 50-code step is 50 × 10 mV/25 = 20 mV, not 4 mV.
	fe.idx = [2]int{0, 0}
	n := 5000
	c := make([]uint8, n)
	for i := range c {
		c[i] = 103
		if (i/250)%2 == 1 {
			c[i] = 153
		}
	}
	fs.frame = &sample.Frame{Seq: 1, SampleS: 2e-9, Traces: []sample.Trace{{Valid: n, Codes8: c}, {Ch: 1, Valid: n, Codes8: c}}}
	if got := do(t, h, "C1:PAVA? AMPL"); got != "C1:PAVA AMPL,2.000000E-02V\n" {
		t.Fatalf("AMPL at 2 mV/div = %q, want 20 mV", got)
	}
}

// A channel's gain trim from the calibration file scales what its codes
// read: a 50-code step at 1 V/div under a 1.05 trim is 2.1 V.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-024
func TestPAVAAppliesGainTrim(t *testing.T) {
	h, fs, fe := newHFE(t)
	fe.idx, fe.trim = [2]int{8, 8}, [2]float64{1.05, 1} // 1 V/div
	n := 5000
	c := make([]uint8, n)
	for i := range c {
		c[i] = 103
		if (i/250)%2 == 1 {
			c[i] = 153
		}
	}
	fs.frame = &sample.Frame{Seq: 1, SampleS: 2e-9, Traces: []sample.Trace{{Valid: n, Codes8: c, CodesPerDiv: 25}, {Ch: 1, Valid: n, Codes8: c, CodesPerDiv: 25}}}
	if got := do(t, h, "C1:PAVA? AMPL"); got != "C1:PAVA AMPL,2.100000E+00V\n" {
		t.Fatalf("trimmed AMPL = %q, want 2.1 V", got)
	}
	if got := do(t, h, "C2:PAVA? AMPL"); got != "C2:PAVA AMPL,2.000000E+00V\n" {
		t.Fatalf("untrimmed AMPL = %q, want 2 V", got)
	}
}

// VDIV and OFST are probe-tip volts: with ATTN 10, VDIV 5 selects the
// 0.5 V/div BNC range and both queries answer at the tip.
// TRLC-LINKS: REQ-SDS-024
func TestVdivOfstFollowProbe(t *testing.T) {
	h, _, fe := newHFE(t)
	do(t, h, "C1:ATTN 10")
	do(t, h, "C1:VDIV 5")
	if idx, _ := fe.Snapshot(); analog.Detents[idx[0]].VdivV != 0.5 {
		t.Fatalf("BNC range %v, want 0.5 V/div", analog.Detents[idx[0]].VdivV)
	}
	if got := do(t, h, "C1:VDIV?"); got != "C1:VDIV 5.00E+00V\n" {
		t.Fatalf("VDIV? = %q", got)
	}
	do(t, h, "C1:OFST 7")
	if got := do(t, h, "C1:OFST?"); got != "C1:OFST 7.00E+00V\n" {
		t.Fatalf("OFST? = %q", got)
	}
}

// The guide's <source>:TRLV and <source>:TRSL forms address the trigger
// source's level and slope; another channel has none.
// TRLC-LINKS: REQ-SDS-024
func TestChannelPrefixedTriggerLevelAndSlope(t *testing.T) {
	h, fs, _ := newHFE(t)
	fs.stats.TrigSource = 1
	fs.stats.TrigCode = 29934
	fs.stats.TrigRising = true
	if got := do(t, h, "C2:TRLV?"); got != "C2:TRLV 1.65E+00V\n" {
		t.Fatalf("C2:TRLV? = %q", got)
	}
	if got := do(t, h, "C2:TRSL?"); got != "C2:TRSL POS\n" {
		t.Fatalf("C2:TRSL? = %q", got)
	}
	if got := do(t, h, "C2:TRSL NEG"); got != "" {
		t.Fatalf("C2:TRSL NEG replied %q", got)
	}
	if got := do(t, h, "C1:TRLV?"); got == "" || strings.HasPrefix(got, "C1:TRLV") {
		t.Fatalf("C1:TRLV? with source C2 = %q, want an error", got)
	}
}

// TRDL drives the trigger position: a positive delay puts the trigger right
// of centre, and a delay off the screen is refused. ARM is a single
// acquisition; FRTR forces a trigger.
// TRLC-LINKS: REQ-SDS-024
func TestTRDLMovesTriggerPosition(t *testing.T) {
	h, fs, _ := newHFE(t) // 500 us/div: the screen is 5 ms
	if got := do(t, h, "TRDL 1.5MS"); got != "" || math.Abs(fs.stats.TrigPosFrac-.8) > 1e-9 {
		t.Fatalf("TRDL 1.5MS: %q frac %v", got, fs.stats.TrigPosFrac)
	}
	if got := do(t, h, "TRDL?"); got != "TRDL 1.50E-03s\n" {
		t.Fatalf("TRDL? = %q", got)
	}
	if got := do(t, h, "TRDL 3MS"); got != "Data out of range\n" || math.Abs(fs.stats.TrigPosFrac-.8) > 1e-9 {
		t.Fatalf("TRDL 3MS: %q frac %v", got, fs.stats.TrigPosFrac)
	}
	fs.calls = nil
	do(t, h, "ARM")
	do(t, h, "FRTR")
	if strings.Join(fs.calls, ",") != "single,force" {
		t.Fatalf("ARM, FRTR called %v", fs.calls)
	}
	if got := do(t, h, "TRMD?"); got != "TRMD SINGLE\n" {
		t.Fatalf("after ARM, TRMD? = %q", got)
	}
}

type liveFE struct{ *fakeFE }

// TRLC-LINKS: REQ-SDS-024
func (f liveFE) ProbeFactor(ch int) float64 { return f.probe[ch] }

// TRLC-LINKS: REQ-SDS-024
func (f liveFE) Coupling(ch int) int { return f.cpl[ch] }

type traceDisp struct {
	fakeDisplay
	on [2]bool
}

// TRLC-LINKS: REQ-SDS-024
func (d *traceDisp) TraceOn(ch int) bool { return d.on[ch] }

// TRLC-LINKS: REQ-SDS-024
func (d *traceDisp) SetTraceOn(ch int, on bool) { d.on[ch] = on }

// Probe, coupling and trace visibility changed on the panel read back over
// SCPI, and TRA reaches the screen.
// TRLC-LINKS: REQ-SDS-024
func TestChannelQueriesFollowThePanel(t *testing.T) {
	h, _, fe := newHFE(t)
	h.fe = liveFE{fe}
	d := &traceDisp{on: [2]bool{true, true}}
	h.disp = d
	fe.probe[0], fe.cpl[1] = 10, analog.CplAC // set on the panel
	d.on[1] = false
	if got := do(t, h, "C1:ATTN?"); got != "C1:ATTN 10\n" {
		t.Fatalf("ATTN? = %q", got)
	}
	if got := do(t, h, "C2:CPL?"); got != "C2:CPL A1M\n" {
		t.Fatalf("CPL? = %q", got)
	}
	if got := do(t, h, "C2:TRA?"); got != "C2:TRA OFF\n" {
		t.Fatalf("TRA? = %q", got)
	}
	do(t, h, "C1:TRA OFF")
	if d.on[0] {
		t.Fatal("C1:TRA OFF left the trace on screen")
	}
}

// TRLC-LINKS: REQ-SDS-024
func TestScreenshotCanReadDisplayState(t *testing.T) {
	h, _ := newH(t)
	h.shot = func() []byte { _ = h.Inverted(); return []byte("BMP") }
	done := make(chan []byte, 1)
	go func() { done <- h.HandleLine([]byte("SCDP;*OPC?")) }()
	select {
	case got := <-done:
		if !bytes.HasPrefix(got, []byte("BMP")) || !bytes.Contains(got, []byte("1")) {
			t.Fatalf("compound response %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("screenshot deadlocked reading display state")
	}
}

// Precision is a distinct live acquisition mode, not normal sampling.
// TRLC-LINKS: REQ-SDS-024
func TestAcquisitionQueryPrecision(t *testing.T) {
	h, fs := newH(t)
	fs.stats.AcqMode = engine.AcqPrecision
	if got := do(t, h, "ACQW?"); got != "ACQW PRECISION\n" {
		t.Fatalf("got %q", got)
	}
}

// PAVA? ALL lists every parameter with the value its own query gives.
// TRLC-LINKS: REQ-SDS-024
func TestPAVAAll(t *testing.T) {
	h, fs := newH(t)
	n := 5000
	c := make([]uint8, n)
	for i := range c {
		c[i] = 103
		if (i/250)%2 == 1 {
			c[i] = 153
		}
	}
	fs.frame = &sample.Frame{Seq: 1, SampleS: 2e-9, Traces: []sample.Trace{{Valid: n, Codes8: c}, {Ch: 1, Valid: n, Codes8: c}}}
	all := strings.TrimSuffix(do(t, h, "C1:PAVA? ALL"), "\n")
	parts := strings.Split(strings.TrimPrefix(all, "C1:PAVA ALL,"), ",")
	if len(parts) != 2*len(pavaOrder) {
		t.Fatalf("ALL reply %q", all)
	}
	for i, name := range pavaOrder {
		one := do(t, h, "C1:PAVA? "+name)
		if want := "C1:PAVA " + name + "," + parts[2*i+1] + "\n"; parts[2*i] != name || one != want {
			t.Fatalf("%s: ALL gives %s,%s, single %q", name, parts[2*i], parts[2*i+1], one)
		}
	}
}

// A probe factor that is not a finite number is refused: an infinite probe
// made every scaled figure infinite, and /api/status (JSON) stopped encoding,
// leaving the web page without a connection.
// TRLC-LINKS: REQ-SDS-024
func TestATTNRefusesNonFinite(t *testing.T) {
	h, _, fe := newHFE(t)
	do(t, h, "C1:ATTN 10")
	for _, v := range []string{"INF", "-INF", "NAN", "1E999"} {
		do(t, h, "C1:ATTN "+v)
		if p := fe.probe[0]; p != 10 {
			t.Errorf("C1:ATTN %s left the probe at %v, want 10 kept", v, p)
		}
	}
}

// PAVA? measures a 12-bit trace on its 8-bit view at its own codes a
// division: the same square as 8-bit codes reads the same.
// TRLC-LINKS: REQ-SDS-024
func TestPAVAReadsTwelveBitTraces(t *testing.T) {
	h, fs := newH(t)
	n := 5000
	c := make([]uint8, n)
	w := make([]uint16, n)
	for i := range c {
		c[i] = 78
		if (i/250)%2 == 1 {
			c[i] = 178
		}
		w[i] = uint16(c[i]) << 8
	}
	fs.frame = &sample.Frame{Seq: 1, SampleS: 2e-9, Traces: []sample.Trace{{Valid: n, Codes8: c}, {Ch: 1, Valid: n, Codes8: c}}}
	want := do(t, h, "C1:PAVA? ALL")
	f12 := sample.CodeFormat{Bits: 12, Storage: sample.U16, Shift: 4, Max: 0xFFF0, Mid: 0x8000}
	fs.frame = &sample.Frame{Seq: 2, SampleS: 2e-9, Traces: []sample.Trace{
		{Valid: n, Codes16: w, Format: f12, CodesPerDiv: 25 * 256}, {Ch: 1, Valid: n, Codes16: w, Format: f12, CodesPerDiv: 25 * 256},
	}}
	if got := do(t, h, "C1:PAVA? ALL"); got != want || !strings.Contains(want, "AMPL,4.00") {
		t.Fatalf("12-bit PAVA? ALL\n%q\nwant the 8-bit\n%q", got, want)
	}
}

// unusedControls are the instrument's controls these commands never stage.
type unusedControls struct{}

// TRLC-LINKS: REQ-SDS-024
func (unusedControls) SetTrigPosFrac(float64) {}

// TRLC-LINKS: REQ-SDS-024
func (unusedControls) SetMemDepth(n int) int { return n }

// TRLC-LINKS: REQ-SDS-024
func (unusedControls) SetTrigType(int) {}

// TRLC-LINKS: REQ-SDS-024
func (unusedControls) SetHoldoff(s float64) float64 { return s }

// TRLC-LINKS: REQ-SDS-024
func (unusedControls) SetPulseParams(_, _, _ float64, _ int) {}

// TRLC-LINKS: REQ-SDS-024
func (unusedControls) SetSlopeParams(_, _, _, _ float64, _ int) {}

// TRLC-LINKS: REQ-SDS-024
func (unusedControls) SetVideoParams(_, _ int, _ bool) {}

// TRLC-LINKS: REQ-SDS-024
func (unusedControls) SetEresLen(int) {}

// A channel that is off is not sampled: it has no waveform, no descriptor and
// no measurement to give, and the one that is on keeps its own.
// TRLC-LINKS: REQ-SDS-024
func TestAnOffChannelHasNoWaveform(t *testing.T) {
	h, sc := newH(t)
	for ch := range sc.frame.Traces {
		sc.frame.Traces[ch].Unread = ch == 1
	}
	for _, q := range []string{"C2:WF? DAT2", "C2:WF? DESC", "C2:WF? ALL"} {
		if got := do(t, h, q); got != "Settings conflict\n" {
			t.Errorf("%s: %q", q, got)
		}
	}
	if got := do(t, h, "C2:PAVA? PKPK"); !strings.Contains(got, "****") {
		t.Errorf("a measurement of a channel that is off: %q", got)
	}
	if got := do(t, h, "C1:WF? DAT2"); !strings.HasPrefix(got, "C1:WF ALL,#9") {
		t.Errorf("C1, which is on: %.20q", got)
	}
}

// TRLV and TRSL on a channel with INVS on are the inverted trace's: the
// comparator stands at the other sign.
// TRLC-LINKS: REQ-SDS-024, REQ-SDS-098
func TestTheTriggerOfAnInvertedChannel(t *testing.T) {
	h, fs, _ := newHFE(t)
	lv, _ := h.lv.(*board.Levels)
	h.OnInverted(lv.SetInverted)
	do(t, h, "TRLV 1.5")
	up := do(t, h, "TRLV?")
	code := fs.stats.TrigCode
	do(t, h, "C1:INVS ON")
	if got := do(t, h, "TRLV?"); got != strings.Replace(up, "TRLV ", "TRLV -", 1) || fs.stats.TrigCode != code {
		t.Errorf("INVS on: %q, was %q; code %d, was %d", got, up, fs.stats.TrigCode, code)
	}
	do(t, h, "TRLV 1.5")
	if got := do(t, h, "TRLV?"); got != up || fs.stats.TrigCode <= code {
		t.Errorf("1.5 V on the inverted trace: %q, code %d", got, fs.stats.TrigCode)
	}
}
