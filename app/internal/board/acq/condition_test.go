// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"io"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// The screen window is the live window and, asked for, its envelope, as
// the record's words place them; a Record request is the whole record.
// TRLC-LINKS: REQ-SDS-010
func TestScreenWindow(t *testing.T) {
	b, _, _ := newTestBoard()
	m := sramcapture.Metadata{Length: 1 << 19, TriggerIndex: 1 << 18, SamplesPerWord: 1, FractionBits: 8, SampleRateHz: 500e6 / 16}
	b.SetRecord(m)
	b.armedPlan.WinSamples = 50000
	rd, ok := b.Readout().(hal.ScreenReader)
	if !ok {
		t.Fatal("the readout places no screen window")
	}
	for _, req := range []hal.ScreenRequest{{PosFrac: .5}, {PosFrac: .2, PreRoom: 3000}, {PosFrac: .5, Envelope: true}, {PosFrac: .8, PreRoom: 1000, Envelope: true}} {
		w, err := rd.ScreenWindow(req)
		if err != nil {
			t.Fatal(err)
		}
		off, words := LiveSRAMWindowPre(m, 50000, req.PosFrac, req.PreRoom)
		var bucket uint32
		if req.Envelope {
			bucket, off, words = EnvelopeWindow(off, words, sramcapture.EnvelopeBucketsQ8, m.Length, uint32(req.PreRoom))
		}
		gotOff, gotWords, gotBucket, err := WindowWords(m, w)
		if err != nil || gotOff != off || gotWords != words || gotBucket != bucket {
			t.Errorf("%+v: %d+%d /%d (%v), want %d+%d /%d", req, gotOff, gotWords, gotBucket, err, off, words, bucket)
		}
	}
	w, err := rd.ScreenWindow(hal.ScreenRequest{PosFrac: .2, PreRoom: 1000, Envelope: true, Record: true})
	if err != nil {
		t.Fatal(err)
	}
	if off, words, bucket, err := WindowWords(m, w); err != nil || off != 0 || words != m.Length || bucket != 0 {
		t.Errorf("the whole record: %d+%d /%d (%v), want 0+%d raw", off, words, bucket, err, m.Length)
	}
}

// offsetMem recalls a flat line at code 128 as the converters of cal digitize it: each
// with its own offset.
type offsetMem struct {
	rampMem
	cal *InterleaveCalibration
}

// TRLC-LINKS: REQ-SDS-016
func (m *offsetMem) RecallForward(_ context.Context, offset, count uint32, dst io.Writer) (int64, error) {
	b := make([]byte, 4*count)
	for i := range b {
		off := m.cal.Offset[i%2]
		b[i] = byte(128 + int(off[(2*int(offset)+i/2)%len(off)]))
	}
	n, err := dst.Write(b)
	return int64(n), err
}

// TRLC-LINKS: REQ-SDS-016
func (m *offsetMem) RecallReadsOf(ctx context.Context, md sramcapture.Metadata, reads ...sramcapture.RecordRead) error {
	for _, r := range reads {
		if r.Bucket != 0 {
			return m.rampMem.RecallReadsOf(ctx, md, reads...)
		}
		if _, err := m.RecallForward(ctx, r.Offset, r.Count, r.Dst); err != nil {
			return err
		}
	}
	return nil
}

// Read conditions what it read: a full-rate main window gets the
// calibration's precision words in the frame's storage, an envelope main
// window loses the converters' offsets and is in time order, a view
// window keeps no precision words, and a caller's empty storage stays
// none where nothing wrote it.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-040
func TestReadConditions(t *testing.T) {
	m := &fakeMem{freezeAt: 1, caps: map[string]bool{}}
	mem := &offsetMem{rampMem: rampMem{m}}
	b := New(Config{Memory: mem, Panel: &cs3Log{}})
	b.ProbeImage(func(string, ...any) {})
	cal := &InterleaveCalibration{Vdiv: [2]float64{1, 1}, Offset: [2][5]float64{{1, -1, 0, 0, 0}, {2, -2, 0, 0, 0}}}
	mem.cal = cal
	b.SetInterleaveCalibration(cal)
	b.SetRecordScale([2]float64{1, 1})
	md := sramcapture.Metadata{Length: 8192, TriggerIndex: 4096, SamplesPerWord: 2, Decimation: 1, SampleRateHz: 500e6, Revision: 10}
	b.SetRecord(md)
	var raw [2][]uint8
	b.SetRawObserver(func(c1, c2 []uint8) { raw = [2][]uint8{append([]uint8(nil), c1...), append([]uint8(nil), c2...)} })
	read := func(w hal.Window, f *sample.Frame) {
		t.Helper()
		if err := b.Readout().Read(context.Background(), hal.ReadRequest{Windows: []hal.Window{w}}, []*sample.Frame{f}, nil); err != nil {
			t.Fatal(err)
		}
	}
	f := RecordFrame(4096)
	store := [2][]uint16{make([]uint16, 0, 4096), make([]uint16, 0, 4096)}
	f.Traces[0].Precision, f.Traces[1].Precision = store[0], store[1]
	f.SampleS = 2e-9
	read(Window(md, sample.Main, 3072, 2048, 0), f)
	if len(raw[0]) != 4096 {
		t.Fatal("the raw codes were not observed")
	}
	if f.Cond.Filter == "" {
		t.Fatal("a full-rate main window not conditioned")
	}
	for ch := range 2 {
		p := f.Precision(ch)
		if len(p) != 4096 || &p[:1][0] != &store[ch][:1][0] {
			t.Fatalf("C%d: precision words %d, not in the caller's storage", ch+1, len(p))
		}
		for i, v := range p { // the converters' offsets are gone
			if v < 128<<8-8 || v > 128<<8+8 {
				t.Fatalf("C%d: sample %d of a flat line reads %#x (code %d)", ch+1, i, v, raw[ch][i])
			}
		}
	}
	env := RecordFrame(2 * 512)
	env.SampleS = 2e-9
	read(Window(md, sample.Main, 0, 8192, 16), env)
	if env.Content != sample.PeakPairs || !env.Flags.Has(sample.Ordered) {
		t.Fatalf("envelope %v flags %v", env.Content, env.Flags)
	}
	view := RecordFrame(2048)
	view.Traces[0].Precision = make([]uint16, 2048)
	read(Window(md, sample.RoleView(0), 3584, 1024, 0), view)
	if view.Precision(0) != nil {
		t.Fatal("a view window kept precision words")
	}
}

// The converters' own samples are drawn joined by lines (sample.Interp), as
// the CML+'s engine drew them at its native rates; a decimated record's are
// not.
// TRLC-LINKS: REQ-SDS-010
func TestFullRateFramesInterpolate(t *testing.T) {
	for _, c := range []struct {
		decim uint32
		want  bool
	}{{1, true}, {16, false}} {
		b, _, _ := newTestBoard()
		b.SetReadProgress(nil)
		b.SetRecord(sramcapture.Metadata{Length: 4096, TriggerIndex: 2048, SamplesPerWord: 2, Revision: 10, Interleaved: true, Decimation: c.decim})
		f := &sample.Frame{}
		w := Window(b.Record(), sample.Main, 1024, 1024, 0)
		if err := b.Readout().Read(context.Background(), hal.ReadRequest{Windows: []hal.Window{w}}, []*sample.Frame{f}, b.Platform().Service); err != nil {
			t.Fatal(err)
		}
		if got := f.Flags.Has(sample.Interp); got != c.want {
			t.Errorf("decimation %d: interpolated %v, want %v", c.decim, got, c.want)
		}
	}
}
