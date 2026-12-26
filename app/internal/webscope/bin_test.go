// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/webserver/wire"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// getBin fetches /api/frame.bin and returns the decoded frame.
// TRLC-LINKS: REQ-SDS-163
func getBin(t *testing.T, s *Server, url string) wire.Frame {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, url, nil))
	f, err := wire.DecodeFrame(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("%s: %d bytes: %v", url, rec.Body.Len(), err)
	}
	return f
}

// refReply builds a frame reply directly via the shared buildReply path — the
// SAME code the binary endpoint runs — so it is the reference the served
// frame is validated against.
// TRLC-LINKS: REQ-SDS-163
func refReply(s *Server, cols int, full bool, since uint64) wire.FrameReply {
	off, vpc := s.vertScales()
	st := s.sc.Snapshot()
	posFrac := st.TrigPosFrac
	if !(posFrac >= 0 && posFrac <= 1) {
		posFrac = 0.5
	}
	var rep wire.FrameReply
	s.sc.WithFrame(func(f *sample.Frame) {
		rep = s.buildReply(f, cols, full, since, off, vpc, posFrac, st.Running && !st.Single)
	})
	rep.As = [2]wire.ReadAs{{Coupling: "DC", Probe: 1}, {Coupling: "DC", Probe: 1}} // nothing else is set
	return rep
}

// columns is a trace's codes over the frame's columns, -1 in the margins, as
// binframe.js draws them.
// TRLC-LINKS: REQ-SDS-163
func columns(tr *wire.FrameTrace, cols int) []int16 {
	out := make([]int16, cols)
	for i := range out {
		out[i] = -1
	}
	copy(out[tr.Head:], widen(tr.Codes.U8))
	return out
}

// widen is 8-bit codes as the reply's int16 values.
// TRLC-LINKS: REQ-SDS-163
func widen(c []uint8) []int16 {
	out := make([]int16, len(c))
	for i, v := range c {
		out[i] = int16(v)
	}
	return out
}

// TestBinFrameParity: for every frame shape, the served frame must
// reconstruct element-wise to the reply's arrays, and its header must carry
// the same scalar fields.
// TRLC-LINKS: REQ-SDS-163
func TestBinFrameParity(t *testing.T) {
	deepC := func(n int) ([]uint8, []uint8) {
		c1, c2 := make([]uint8, n), make([]uint8, n)
		for i := range c1 {
			c1[i] = uint8(i % 251)
			c2[i] = uint8((i * 7) % 249)
		}
		return c1, c2
	}
	shapes := []struct {
		name string
		f    *sample.Frame
		deep bool
		env  bool
	}{
		{"native-windowed", func() *sample.Frame {
			c1, c2 := deepC(2048)
			return &sample.Frame{
				Seq:       11,
				WinPoints: 2048,
				TriggerAt: 1024,
				SampleS:   800e-9,
				Snapshot:  sample.Settings{TdivS: 500e-6, DisplayedS: 500e-6},
				Traces:    []sample.Trace{{Codes8: c1, Valid: 2048}, {Ch: 1, Codes8: c2, Valid: 2048}},
			}
		}(), false, false},
		{"native-interp", func() *sample.Frame {
			c1, c2 := deepC(400)
			return &sample.Frame{
				Seq:       12,
				WinPoints: 320,
				TriggerAt: 200,
				SampleS:   25e-9,
				Flags:     sample.Interp,
				Snapshot:  sample.Settings{TdivS: 1e-6, DisplayedS: 1e-6},
				Traces:    []sample.Trace{{Codes8: c1, Valid: 400}, {Ch: 1, Codes8: c2, Valid: 400}},
			}
		}(), false, false},
		{"deep-trig-edge-start", func() *sample.Frame {
			c1, c2 := deepC(6144)
			// Edge near the record start: the record is served VERBATIM (the client
			// centres it), so there are no head/tail margins regardless of edge pos.
			return &sample.Frame{
				Seq:       13,
				WinPoints: 2048,
				TriggerAt: 100,
				SampleS:   1.6e-6,
				Snapshot:  sample.Settings{TdivS: 1e-3, DisplayedS: 1e-3},
				Traces:    []sample.Trace{{Codes8: c1, Valid: 6144}, {Ch: 1, Codes8: c2, Valid: 6144}},
			}
		}(), true, false},
		{"deep-trig-edge-end", func() *sample.Frame {
			c1, c2 := deepC(6144)
			// Edge near the record end: still served verbatim, still no margins.
			return &sample.Frame{
				Seq:       14,
				WinPoints: 2048,
				TriggerAt: 6100,
				SampleS:   1.6e-6,
				Snapshot:  sample.Settings{TdivS: 1e-3, DisplayedS: 1e-3},
				Traces:    []sample.Trace{{Codes8: c1, Valid: 6144}, {Ch: 1, Codes8: c2, Valid: 6144}},
			}
		}(), true, false},
		{"deep-freerun", func() *sample.Frame {
			c1, c2 := deepC(6144)
			return &sample.Frame{
				Seq:       15,
				WinPoints: 2048,
				TriggerAt: -1,
				SampleS:   1.6e-6,
				Snapshot:  sample.Settings{TdivS: 1e-3, DisplayedS: 1e-3},
				Traces:    []sample.Trace{{Codes8: c1, Valid: 6144}, {Ch: 1, Codes8: c2, Valid: 6144}},
			}
		}(), true, false},
		{"envelope", func() *sample.Frame {
			mk := func(base int) []uint8 {
				e := make([]uint8, 800)
				for i := range e {
					e[i] = uint8((base + i) % 255)
				}
				return e
			}
			c1, c2 := deepC(800)
			return &sample.Frame{
				Seq:       16,
				WinPoints: 800,
				TriggerAt: -1,
				SampleS:   1e-4,
				Flags:     sample.Envelope,
				Snapshot:  sample.Settings{TdivS: 0.01, DisplayedS: 0.01},
				Traces:    []sample.Trace{{Codes8: c1, Valid: 800, Min8: mk(0)[:800], Max8: mk(50)[:800]}, {Ch: 1, Codes8: c2, Valid: 800, Min8: mk(100)[:800], Max8: mk(150)[:800]}},
			}
		}(), false, true},
	}
	for _, tc := range shapes {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeScope{frame: tc.f, fresh: true}
			s := newServer(fs, nil, nil, nil)
			want := refReply(s, 2048, true, 0)
			got := getBin(t, s, "/api/frame.bin?since=0&cols=2048&full=1")

			if (got.Header.Depth != 0) != tc.deep || slices.Contains(got.Header.Flags, wire.FlagEnvelope) != tc.env {
				t.Fatalf("depth %d flags %v, want deep %v envelope %v", got.Header.Depth, got.Header.Flags, tc.deep, tc.env)
			}
			var ref wire.Frame
			ref.FromReply(want)
			b, err := wire.EncodeFrame(&ref)
			if err != nil {
				t.Fatal(err)
			}
			if ref, err = wire.DecodeFrame(b); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Header, ref.Header) {
				t.Fatalf("header mismatch:\n got %+v\nwant %+v", got.Header, ref.Header)
			}
			if len(got.Traces) != 2 {
				t.Fatalf("%d traces", len(got.Traces))
			}
			for ch, w := range [2]struct{ c, lo, hi []int16 }{{want.C1, want.E1Min, want.E1Max}, {want.C2, want.E2Min, want.E2Max}} {
				tr := &got.Traces[ch]
				if tc.env {
					if !reflect.DeepEqual(widen(tr.Min.U8), w.lo) || !reflect.DeepEqual(widen(tr.Max.U8), w.hi) {
						t.Fatalf("C%d envelope mismatch", ch+1)
					}
					continue
				}
				if n := tr.Head + tr.Codes.Len() + tr.Tail; n != got.Header.Cols {
					t.Fatalf("C%d: %d columns, want %d (head %d tail %d)", ch+1, n, got.Header.Cols, tr.Head, tr.Tail)
				}
				if !reflect.DeepEqual(columns(tr, got.Header.Cols), w.c) {
					t.Fatalf("C%d reconstruction mismatch (head %d tail %d)", ch+1, tr.Head, tr.Tail)
				}
				// Deep frames serve the raw record VERBATIM (the web centers it
				// client-side via edge_frac), so there are NEVER -1 margins to encode —
				// head and tail are 0 even with the edge near a record end.
				if tc.deep && (tr.Head != 0 || tr.Tail != 0) {
					t.Fatalf("%s: head=%d tail=%d, want 0/0 (raw record has no blank margins)", tc.name, tr.Head, tr.Tail)
				}
			}
		})
	}
}

// TRLC-LINKS: REQ-SDS-163
func TestBinFrameUnchanged(t *testing.T) {
	c := make([]uint8, 2048)
	f := &sample.Frame{Seq: 9, WinPoints: 2048, TriggerAt: 100, SampleS: 1e-6, Traces: []sample.Trace{{Codes8: c, Valid: 2048}, {Ch: 1, Codes8: c, Valid: 2048}}}
	fs := &fakeScope{frame: f, fresh: true}
	s := newServer(fs, nil, nil, nil)
	if f := getBin(t, s, "/api/frame.bin?since=9&cols=2048&full=1"); !f.Header.Unchanged || f.Header.Seq != 9 || len(f.Traces) != 0 {
		t.Fatalf("unchanged: %+v", f.Header)
	}
	// No frame published yet → unchanged with seq 0.
	fs2 := &fakeScope{}
	s2 := newServer(fs2, nil, nil, nil)
	rep2 := getBin(t, s2, "/api/frame.bin?since=0")
	if !rep2.Header.Unchanged || rep2.Header.Seq != 0 {
		t.Fatalf("nil frame: %+v", rep2.Header)
	}
}

// TestBinFrameLongPollDegrade: without a frameWaiter the handler seq-polls;
// with since==seq and a short waitms it must return unchanged after the wait
// rather than hanging.
// TRLC-LINKS: REQ-SDS-163
func TestBinFrameLongPollDegrade(t *testing.T) {
	c := make([]uint8, 256)
	f := &sample.Frame{Seq: 3, WinPoints: 256, TriggerAt: 128, SampleS: 1e-6, Traces: []sample.Trace{{Codes8: c, Valid: 256}, {Ch: 1, Codes8: c, Valid: 256}}}
	fs := &fakeScope{frame: f, fresh: true}
	s := newServer(fs, nil, nil, nil)
	rep := getBin(t, s, "/api/frame.bin?since=3&waitms=50")
	if !rep.Header.Unchanged || rep.Header.Seq != 3 {
		t.Fatalf("degraded long-poll: %+v", rep.Header)
	}
}

// TestBinFrameRawShape: raw=1 serves the un-windowed record — payload is the
// verbatim C1/C2 bytes, header carries sample_s + the sub-sample edge_x, and
// no measurements are computed.
// TRLC-LINKS: REQ-SDS-163
func TestBinFrameRawShape(t *testing.T) {
	const n = 300
	c1, c2 := make([]uint8, n), make([]uint8, n)
	for i := range c1 {
		c1[i] = uint8(i % 251)
		c2[i] = uint8((i * 3) % 249)
	}
	f := &sample.Frame{
		Seq:       31,
		WinPoints: 200,
		TriggerAt: 123.625,
		SampleS:   1e-8,
		SourcePtp: 140,
		Snapshot:  sample.Settings{TdivS: 5e-6, DisplayedS: 5e-6},
		Status:    sample.Status{Triggered: true, Degraded: true},
		Traces:    []sample.Trace{{Codes8: c1, Valid: n}, {Ch: 1, Codes8: c2, Valid: n}},
	}
	fs := &fakeScope{frame: f, fresh: true}
	s := newServer(fs, nil, nil, nil)

	got := getBin(t, s, "/api/frame.bin?since=0&raw=1")
	rep := got.Header
	if !rep.Raw || rep.Unchanged || len(got.Traces) != 2 {
		t.Fatalf("raw %v unchanged %v, %d traces", rep.Raw, rep.Unchanged, len(got.Traces))
	}
	if rep.WinCols != 200 || rep.Cols != n || rep.SampleS != 1e-8 || rep.EdgeX != 123.625 || !rep.Trigd {
		t.Fatalf("raw header: cols=%d sample_s=%v edge_x=%v trigd=%v", rep.Cols, rep.SampleS, rep.EdgeX, rep.Trigd)
	}
	if !rep.Degraded {
		t.Fatal("raw header must carry the half-capture degraded flag (bandcheck reads it)")
	}
	for ch, want := range [][]uint8{c1, c2} {
		tr := &got.Traces[ch]
		if tr.Meas != nil {
			t.Fatal("raw shape must not compute measurements")
		}
		if !slices.Equal(tr.Codes.U8, want) {
			t.Fatalf("C%d: the raw codes are not the record's (%d of %d)", ch+1, tr.Codes.Len(), n)
		}
	}
	// ColSpanS is the whole-record time.
	if got, want := rep.ColSpanS, float64(n)*1e-8; got != want {
		t.Fatalf("col_span_s = %v, want %v", got, want)
	}

	// unchanged short-circuit still applies.
	if again := getBin(t, s, "/api/frame.bin?since=31&raw=1"); !again.Header.Unchanged || len(again.Traces) != 0 {
		t.Fatalf("raw unchanged: %+v", again.Header)
	}
}

type rawLeaseScope struct {
	*fakeScope
	lease time.Duration
}

// TRLC-LINKS: REQ-SDS-010, REQ-SDS-019, REQ-SDS-067
func (s *rawLeaseScope) LeaseRawTurn(d time.Duration) { s.lease = d }

// TRLC-LINKS: REQ-SDS-010, REQ-SDS-019, REQ-SDS-067
func TestRawFeedRequestsChronologicalSamples(t *testing.T) {
	sc := &rawLeaseScope{fakeScope: &fakeScope{}}
	s := newServer(sc, nil, nil, nil)
	getBin(t, s, "/api/frame.bin")
	if sc.lease != 0 {
		t.Fatal("display requested raw acquisition")
	}
	getBin(t, s, "/api/frame.bin?raw=1")
	if sc.lease != 0 {
		t.Fatal("a raw payload alone requested raw acquisition")
	}
	getBin(t, s, "/api/frame.bin?raw=1&lease=raw")
	if sc.lease != 3*time.Second {
		t.Fatalf("raw lease = %v", sc.lease)
	}
	// a bus search done with its record gives the lease back at once
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/frame.bin?lease=raw&end=1", nil))
	if sc.lease != 0 || rec.Code != http.StatusNoContent {
		t.Fatalf("release: lease %v, status %d", sc.lease, rec.Code)
	}
}

// specLeaseScope records the spectrum lease.
type specLeaseScope struct {
	*fakeScope
	lease time.Duration
}

// TRLC-LINKS: REQ-SDS-070
func (s *specLeaseScope) LeaseSpectrumView(d time.Duration) { s.lease = d }

// The FFT and the spectrogram ask for spectrum frames, the LCD's SPECTRUM
// lease, not the noise-reducing decimated capture (filtered at 4.2 MHz, drawn
// to 15.6 MHz).
// TRLC-LINKS: REQ-SDS-070
func TestSpectrumFeedLeasesSpectrumFrames(t *testing.T) {
	sc := &specLeaseScope{fakeScope: &fakeScope{}}
	s := newServer(sc, nil, nil, nil)
	getBin(t, s, "/api/frame.bin?raw=1&lease=samples")
	if sc.lease != 0 {
		t.Fatal("the sample lease asked for spectrum frames")
	}
	getBin(t, s, "/api/frame.bin?raw=1&lease=spectrum")
	if sc.lease != 3*time.Second {
		t.Fatalf("spectrum lease = %v", sc.lease)
	}
	// the FFT view closed: the lease is given back at once, no frame served
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/frame.bin?lease=spectrum&end=1", nil))
	if sc.lease != 0 || rec.Code != http.StatusNoContent {
		t.Fatalf("release: lease %v, status %d", sc.lease, rec.Code)
	}
}

// TRLC-LINKS: REQ-SDS-163
func TestBinTriggerPositionEndpoints(t *testing.T) {
	for _, pos := range []float64{0, 1} {
		f := &sample.Frame{Seq: 1, WinPoints: 512, TriggerAt: 1024, SampleS: 2e-9, Traces: []sample.Trace{{Codes8: make([]uint8, 2048), Valid: 2048}, {Ch: 1, Codes8: make([]uint8, 2048), Valid: 2048}}}
		scope := &fakeScope{frameGen: func() *sample.Frame { return f }, stats: engine.Stats{TrigPosFrac: pos}}
		s := newServer(scope, nil, nil, nil)
		rep := getBin(t, s, "/api/frame.bin?cols=800")
		if rep.Header.EdgeFrac != pos {
			t.Fatalf("position %g served as %g", pos, rep.Header.EdgeFrac)
		}
	}
}

// sampleLeaseScope records the sample lease.
type sampleLeaseScope struct {
	*fakeScope
	lease time.Duration
}

// TRLC-LINKS: REQ-SDS-207
func (s *sampleLeaseScope) LeaseSampleView(d time.Duration) { s.lease = d }

// A decimated record's lease (lease=samples) is given back as soon as its
// reader is done with it, so the live view comes back at once.
// TRLC-LINKS: REQ-SDS-207
func TestSampleLeaseEnds(t *testing.T) {
	sc := &sampleLeaseScope{fakeScope: &fakeScope{}}
	s := newServer(sc, nil, nil, nil)
	getBin(t, s, "/api/frame.bin?raw=1&lease=samples")
	if sc.lease != 3*time.Second {
		t.Fatalf("sample lease = %v", sc.lease)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/frame.bin?lease=samples&end=1", nil))
	if sc.lease != 0 || rec.Code != http.StatusNoContent {
		t.Fatalf("release: lease %v, status %d", sc.lease, rec.Code)
	}
}
