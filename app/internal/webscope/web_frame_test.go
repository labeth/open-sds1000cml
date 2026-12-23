// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"math"
	"testing"

	"github.com/labeth/open-dso-core/sample"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// TRLC-LINKS: REQ-SDS-163
func TestFrameEndpoint(t *testing.T) {
	f := &sample.Frame{
		Seq:       7,
		WinPoints: 2048,
		TriggerAt: 1024,
		SampleS:   800e-9,
		Snapshot:  sample.Settings{TdivS: 500e-6, DisplayedS: 500e-6},
		Traces:    []sample.Trace{{Codes8: make([]uint8, 2048), Valid: 2048}, {Ch: 1, Codes8: make([]uint8, 2048), Valid: 2048}},
	}
	for i := range f.Codes8(0) {
		f.Codes8(0)[i] = uint8(i % 256)
	}
	fs := &fakeScope{frame: f, fresh: true}
	s := newServer(fs, nil, nil, nil)

	// buildReply is the one shared reply path (behind /api/frame.bin); test it
	// directly for the windowed reply + measurements + scale factors.
	rep := refReply(s, screenCols, false, 0)
	if rep.Seq != 7 || rep.Unchanged || len(rep.C1) != screenCols || len(rep.C2) != screenCols {
		t.Fatalf("frame reply: seq=%d unchanged=%v len=%d/%d", rep.Seq, rep.Unchanged, len(rep.C1), len(rep.C2))
	}
	if rep.M1 == nil || rep.Cols != screenCols || rep.ColSpanS <= 0 {
		t.Fatalf("frame reply missing scale/meas: m1=%v cols=%d span=%v", rep.M1, rep.Cols, rep.ColSpanS)
	}

	// cols param scales the returned column count.
	rep2 := refReply(s, 1280, false, 0)
	if len(rep2.C1) != 1280 || rep2.Cols != 1280 {
		t.Fatalf("cols param ignored: len=%d cols=%d", len(rep2.C1), rep2.Cols)
	}
	// Clamp: absurd cols is bounded by the HANDLER (the /api/frame.bin path).
	got := getBin(t, s, "/api/frame.bin?since=0&cols=99999")
	if got.Header.Cols != 4096 {
		t.Fatalf("cols not clamped: %d", got.Header.Cols)
	}

	// since == current seq → unchanged short-circuit, no samples.
	rep = refReply(s, screenCols, false, 7)
	if !rep.Unchanged || rep.C1 != nil {
		t.Fatalf("expected unchanged reply, got %+v", rep)
	}
}

// TRLC-LINKS: REQ-SDS-163
func TestDeepFrameServesRawRecord(t *testing.T) {
	// full=1 on a deep decimated frame (Valid>WinCols) serves the record VERBATIM
	// — NOT re-centered — reporting the trigger's REAL position (edge_frac =
	// EdgeX/Valid). The web centers/windows it client-side (and homes deep records
	// once, since they are phase-stable), so the display, the super-res gate and
	// the raw-fed stacker share one coordinate system (the raw record). No blank
	// -1 margins: every column is a real captured sample.
	const depth, winCols = 6144, 2048
	f := &sample.Frame{
		Seq:       3,
		WinPoints: winCols,
		TriggerAt: 2000,
		SampleS:   500e-6 * 10 / winCols,
		Snapshot:  sample.Settings{TdivS: 500e-6, DisplayedS: 500e-6},
		Traces:    []sample.Trace{{Codes8: make([]uint8, depth), Valid: depth}, {Ch: 1, Codes8: make([]uint8, depth), Valid: depth}},
	}
	for i := range f.Codes8(0) {
		f.Codes8(0)[i] = uint8(i % 256) // ramp so alignment is checkable
	}
	fs := &fakeScope{frameGen: func() *sample.Frame { return f }, stats: engine.Stats{Running: true, TrigPosFrac: 0.5}}
	s := newServer(fs, nil, nil, nil)

	rep := refReply(s, screenCols, true, 0)
	if len(rep.C1) != depth || rep.Depth != depth {
		t.Fatalf("deep serve length = %d (depth %d), want %d (whole record)", len(rep.C1), rep.Depth, depth)
	}
	if want := 2000.0 / depth; math.Abs(rep.EdgeFrac-want) > 1e-9 {
		t.Fatalf("edge_frac = %v, want %v (EdgeX/Valid — the REAL edge position)", rep.EdgeFrac, want)
	}
	if math.Abs(rep.WinFrac-float64(winCols)/float64(depth)) > 1e-9 {
		t.Fatalf("win_frac = %v, want %v", rep.WinFrac, float64(winCols)/float64(depth))
	}
	// Verbatim: column i is raw sample i, so the sample at the edge column (EdgeX)
	// is the trigger sample, and there are NO -1 margins.
	if got, want := rep.C1[2000], int16(2000%256); got != want {
		t.Fatalf("edge-column sample = %d, want the trigger sample %d (record served verbatim)", got, want)
	}
	if rep.C1[0] == -1 || rep.C1[depth-1] == -1 {
		t.Fatalf("found a -1 margin (%d/%d); the raw record has no blank margins", rep.C1[0], rep.C1[depth-1])
	}
	// col_span_s is the whole-record time (keeps client Nyquist/Δt correct).
	if math.Abs(rep.ColSpanS-float64(depth)*f.SampleS) > 1e-12 {
		t.Fatalf("col_span_s = %v, want %v (whole record)", rep.ColSpanS, float64(depth)*f.SampleS)
	}
}

// TRLC-LINKS: REQ-SDS-163
func TestDtSTrueCapturePitch(t *testing.T) {
	// dt_s must report the TRUE capture time per served point. On the
	// 1–200 ns/div bands col_span_s is a display nominal (the window is sized
	// at 1 ns/sample while the hardware captures every 2 ns, spec 04 §6), so
	// an exporter or decoder using col_span_s/cols there reconstructs a time
	// axis compressed 2×. dt_s carries min(WinCols,Valid)·SampleS/cols instead.

	// Windowed native-fast, class 0x20 shape: 200 ns/div, 2000-sample window
	// at the real 2 ns pitch, DisplayedS carrying the 1 ns nominal.
	f := &sample.Frame{
		Seq:       1,
		WinPoints: 2000,
		TriggerAt: -1,
		SampleS:   2e-9,
		Flags:     sample.Interp,
		Snapshot:  sample.Settings{TdivS: 200e-9, DisplayedS: 200e-9},
		Traces:    []sample.Trace{{Codes8: make([]uint8, 4000), Valid: 4000}, {Ch: 1, Codes8: make([]uint8, 4000), Valid: 4000}},
	}
	s := newServer(&fakeScope{frame: f, fresh: true}, nil, nil, nil)
	rep := refReply(s, 800, false, 0)
	if want := 2000 * 2e-9 / 800; math.Abs(rep.DtS-want) > 1e-18 {
		t.Fatalf("windowed dt_s = %v, want %v (true pitch)", rep.DtS, want)
	}
	if nominal := rep.ColSpanS / float64(rep.Cols); math.Abs(rep.DtS-2*nominal) > 1e-18 {
		t.Fatalf("dt_s = %v, want 2× the nominal col pitch %v on the 0x20 shape", rep.DtS, nominal)
	}
	// The exporter reads dt_s from the binary transport's JSON header — pin
	// that the corrected value (not the nominal) survives the wire.
	if got := getBin(t, s, "/api/frame.bin?since=0&cols=800"); math.Abs(got.Header.DtS-2000*2e-9/800) > 1e-18 {
		t.Fatalf("dt_s over the binary transport = %v, want %v", got.Header.DtS, 2000*2e-9/800)
	}

	// ETS-shaped frame (equivalent-time publish: Valid == WinCols == nCols,
	// SampleS = 10·tdiv/nCols is the reconstructed column pitch): dt_s must
	// agree with col_span_s/cols — ETS spans are honest, no 2× correction.
	fe := &sample.Frame{
		Seq:       9,
		WinPoints: 2500,
		TriggerAt: 1250,
		SampleS:   10 * 50e-9 / 2500,
		Flags:     sample.Interp,
		Snapshot:  sample.Settings{TdivS: 50e-9, DisplayedS: 50e-9},
		Traces:    []sample.Trace{{Codes8: make([]uint8, 2500), Valid: 2500}, {Ch: 1, Codes8: make([]uint8, 2500), Valid: 2500}},
	}
	se := newServer(&fakeScope{frame: fe, fresh: true}, nil, nil, nil)
	repe := refReply(se, 800, false, 0)
	if math.Abs(repe.DtS-repe.ColSpanS/float64(repe.Cols)) > 1e-18 {
		t.Fatalf("ETS-shaped dt_s = %v, want col pitch %v (no correction)", repe.DtS, repe.ColSpanS/float64(repe.Cols))
	}

	// Windowed with a short record (Valid < WinCols): the window clamps to
	// Valid samples and dt_s must clamp with it.
	f2 := &sample.Frame{
		Seq:       2,
		WinPoints: 3000,
		TriggerAt: -1,
		SampleS:   800e-9,
		Snapshot:  sample.Settings{TdivS: 500e-6, DisplayedS: 500e-6},
		Traces:    []sample.Trace{{Codes8: make([]uint8, 1000), Valid: 1000}, {Ch: 1, Codes8: make([]uint8, 1000), Valid: 1000}},
	}
	s2 := newServer(&fakeScope{frame: f2, fresh: true}, nil, nil, nil)
	if rep2, want := refReply(s2, 800, false, 0), 1000*800e-9/800; math.Abs(rep2.DtS-want) > 1e-18 {
		t.Fatalf("clamped dt_s = %v, want %v", rep2.DtS, want)
	}

	// Deep serve: every point is one hardware sample, dt_s == SampleS and
	// agrees exactly with col_span_s/cols.
	f3 := &sample.Frame{
		Seq:       3,
		WinPoints: 2048,
		TriggerAt: 100,
		SampleS:   2.4414e-6,
		Snapshot:  sample.Settings{TdivS: 500e-6, DisplayedS: 500e-6},
		Traces:    []sample.Trace{{Codes8: make([]uint8, 6144), Valid: 6144}, {Ch: 1, Codes8: make([]uint8, 6144), Valid: 6144}},
	}
	s3 := newServer(&fakeScope{frame: f3, fresh: true}, nil, nil, nil)
	rep3 := refReply(s3, 800, true, 0)
	if rep3.Depth != 6144 || rep3.DtS != f3.SampleS {
		t.Fatalf("deep dt_s = %v (depth %d), want SampleS %v", rep3.DtS, rep3.Depth, f3.SampleS)
	}
	if math.Abs(rep3.DtS-rep3.ColSpanS/float64(rep3.Cols)) > 1e-18 {
		t.Fatalf("deep dt_s %v disagrees with col_span_s/cols %v", rep3.DtS, rep3.ColSpanS/float64(rep3.Cols))
	}

	// Envelope frames aggregate many acquisitions — no per-point time, dt_s
	// stays 0 (omitted on the wire).
	f4 := &sample.Frame{
		Seq:      4,
		Flags:    sample.Envelope,
		Snapshot: sample.Settings{TdivS: 10e-3, DisplayedS: 10e-3},
		Traces:   []sample.Trace{{Valid: 800, Min8: make([]uint8, 800)[:800], Max8: make([]uint8, 800)[:800]}, {Ch: 1, Valid: 800, Min8: make([]uint8, 800)[:800], Max8: make([]uint8, 800)[:800]}},
	}
	s4 := newServer(&fakeScope{frame: f4, fresh: true}, nil, nil, nil)
	if rep4 := refReply(s4, 800, false, 0); !rep4.IsEnv || rep4.DtS != 0 {
		t.Fatalf("envelope dt_s = %v (is_env=%v), want 0", rep4.DtS, rep4.IsEnv)
	}
}
