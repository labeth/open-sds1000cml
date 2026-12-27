// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/scopeapp"
	"github.com/labeth/open-dso-core/scpi/host"
	"github.com/labeth/open-sds1000-board/analog"
	scope "github.com/labeth/open-sds1000cml/app"
	"github.com/labeth/open-sds1000cml/app/internal/board"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	"github.com/labeth/open-sds1000cml/app/internal/bus"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// sram is the SRAM capture fabric as a signal seen by both converters: every
// record is whole and triggered. volts of the record's id at a time after the
// trigger, in codes about the middle.
type sram struct {
	acq.Memory
	signal func(id uint32, ns float64) float64
	every  bool // a bucket's extremes are of all its samples, not of two
	cfg    sramcapture.Config
	armed  atomic.Pointer[sramcapture.Config] // cfg, for the test
	at     time.Time
	id     uint32
	hook   func(done, total int)
	buf    [32 << 10]byte
	// qualify: the image with the pulse trigger is loaded (rigImages).
	qualify atomic.Bool
}

// rigImages are the general and the pulse trigger's image of the fabric m.
type rigImages struct {
	acq.ImageSwitcher
	m *sram
}

func (i rigImages) LoadGeneral() error { i.m.qualify.Store(false); return nil }
func (i rigImages) LoadQualify() error { i.m.qualify.Store(true); return nil }
func (i rigImages) HasQualify() bool   { return true }
func (i rigImages) HasStack() bool     { return false }
func (i rigImages) HasPacket() bool    { return false }
func (i rigImages) HasLine() bool      { return false }
func (i rigImages) HasFrame() bool     { return false }
func (i rigImages) HasStream() bool    { return false }
func (i rigImages) HasFast() bool      { return false }

func (m *sram) Arm(_ context.Context, c sramcapture.Config) error {
	m.cfg, m.at = c, time.Now()
	m.armed.Store(&c)
	m.id++
	return nil
}

func (m *sram) meta() sramcapture.Metadata {
	c := m.cfg
	x := sramcapture.Metadata{
		RecordID: m.id, HasRecordIdentity: true, Locked: true, Length: c.PreWords + c.PostWords, TriggerIndex: c.PreWords,
		Revision: 10, Decimation: 1 << c.DecimationLog2, SampleBits: 8, SamplesPerWord: 2, Interleaved: true,
	}
	if c.DecimationLog2 != 0 {
		x.SamplesPerWord, x.FractionBits, x.Interleaved = 1, 8, false
	}
	x.SampleRateHz = 500e6 / float64(x.Decimation)
	return x
}

func (m *sram) Poll() (sramcapture.Metadata, error) {
	x := m.meta()
	if time.Since(m.at) > 2*time.Millisecond {
		x.Frozen, x.Ready, x.Triggered = true, true, true
	} else {
		x.Running = true
	}
	return x, nil
}

func (m *sram) Status() (sramcapture.Metadata, error)       { return m.Poll() }
func (m *sram) Force(context.Context) error                 { return nil }
func (m *sram) Halt(context.Context) error                  { return nil }
func (m *sram) Snapshot(context.Context) ([10]uint8, error) { return [10]uint8{}, nil }
func (m *sram) RestartEncode() error                        { return nil }
func (m *sram) Locked(fn func())                            { fn() }
func (m *sram) Configure(load func() error) error           { return load() }
func (m *sram) SetSpanHook(fn func(done, total int))        { m.hook = fn }
func (m *sram) EnvelopeDiagnostics() (int, string)          { return 0, "" }
func (m *sram) StreamMarksSupported() bool                  { return false }
func (m *sram) StreamMarksAverages() bool                   { return false }
func (m *sram) StreamRingSupported() bool                   { return false }
func (m *sram) SupportsUART() (bool, error)                 { return false, nil }
func (m *sram) SupportsSampleUART() (bool, error)           { return false, nil }
func (m *sram) SupportsI2C() (bool, error)                  { return false, nil }
func (m *sram) SupportsSampleI2C() (bool, error)            { return false, nil }
func (m *sram) SupportsSPI() (bool, error)                  { return false, nil }
func (m *sram) SupportsSampleSPI() (bool, error)            { return false, nil }
func (m *sram) SupportsSENT() (bool, error)                 { return false, nil }
func (m *sram) SupportsUSBLS() (bool, error)                { return false, nil }
func (m *sram) SupportsMIL1553() (bool, error)              { return false, nil }
func (m *sram) SupportsManchester() (bool, error)           { return false, nil }
func (m *sram) SupportsSequence() (bool, error)             { return false, nil }
func (m *sram) SequenceOnly() (bool, error)                 { return false, nil }
func (m *sram) SupportsEnvelope() (bool, error)             { return true, nil }
func (m *sram) SupportsQualifier() (bool, error)            { return m.qualify.Load(), nil }
func (m *sram) SupportsSymbol() (bool, error)               { return false, nil }
func (m *sram) SupportsPanel() (bool, error)                { return false, nil }
func (m *sram) SupportsDecodedCapture() (bool, error)       { return false, nil }
func (m *sram) PacketProtocols() (uint16, error)            { return 0, nil }
func (m *sram) RawOnly() (bool, error)                      { return false, nil }
func (m *sram) BoxDecimation() (bool, error)                { return false, nil }
func (m *sram) PickDecimation() (bool, error)               { return false, nil }
func (m *sram) PickOnAsking() (bool, error)                 { return false, nil }
func (m *sram) SymbolMatches() (uint16, error)              { return 0, nil }

func (m *sram) code(ns float64) byte {
	return byte(min(max(math.Round(128+m.signal(m.id, ns)), 0), 255))
}

// recall writes count words from offset on, or, of a bucket above 0 words, each
// bucket's two extremes as the fabric's envelope does.
func (m *sram) recall(offset, count, bucket uint32, dst io.Writer) (int64, error) {
	x := m.meta()
	q := x.FractionBits == 8
	word := 4 * float64(x.Decimation) // ns
	if q {
		word /= 2
	}
	step, total := max(bucket, 1), int64(0)
	for i := uint32(0); i < count; {
		k := 0
		for ; k+8 <= len(m.buf) && i < count; i++ {
			t := (float64(offset+i*step) - float64(x.TriggerIndex)) * word
			lo := m.code(t)
			hi := m.code(t + word*float64(step)/2)
			if bucket > 0 {
				lo, hi = min(lo, hi), max(lo, hi)
			}
			for k := uint32(0); m.every && k < bucket; k++ {
				a := m.code(t + float64(k)*word)
				b := a
				if !q {
					b = m.code(t + (float64(k)+.5)*word)
				}
				lo, hi = min(lo, a, b), max(hi, a, b)
			}
			switch {
			case q && bucket > 0:
				copy(m.buf[k:], []byte{0, lo, 0, lo, 0, hi, 0, hi})
				k += 8
			case q:
				copy(m.buf[k:], []byte{0, lo, 0, lo})
				k += 4
			default:
				// CH1's and CH2's, CH2's half a sample later: a record of the
				// one-channel mode is all four in time order
				copy(m.buf[k:], []byte{lo, m.code(t + word/4), hi, m.code(t + 3*word/4)})
				k += 4
			}
		}
		n, err := dst.Write(m.buf[:k])
		if total += int64(n); err != nil {
			return total, err
		}
		if m.hook != nil {
			m.hook(int(i), int(count))
		}
	}
	return total, nil
}

func (m *sram) Recall(_ context.Context, offset, count uint32, dst io.Writer) (int64, error) {
	return m.recall(offset, count, 0, dst)
}

func (m *sram) RecallForward(_ context.Context, offset, count uint32, dst io.Writer) (int64, error) {
	return m.recall(offset, count, 0, dst)
}

func (m *sram) RecallReadsOf(_ context.Context, _ sramcapture.Metadata, reads ...sramcapture.RecordRead) error {
	for _, r := range reads {
		if _, err := m.recall(r.Offset, r.Count, r.Bucket, r.Dst); err != nil {
			return err
		}
	}
	return nil
}

// recordRig is this scope's application over its own acquisition board, with
// only the SRAM (sram) and the front end's chips not there.
type recordRig struct {
	*scopeapp.Env
	t   *testing.T
	url string
	mem *sram // newRecordRigOn's
	c   *composition
}

// newRecordRig runs the application on signal. When the test ends no hold on a
// long record may have been forgotten or dropped twice; a record given back is
// overwritten meanwhile, so that who still reads it is seen.
func newRecordRig(t *testing.T, signal func(id uint32, ns float64) float64) *recordRig {
	t.Helper()
	return newRecordRigOn(t, &sram{signal: signal})
}

// newRecordRigOn is newRecordRig over fabric m.
func newRecordRigOn(t *testing.T, m *sram) *recordRig {
	t.Helper()
	r := rigOn(t, m, nullBus{}, rigImages{m: m})
	r.mem = m
	return r
}

// rigOn is newRecordRig on the fabric m, the bus p and the images im, its
// parts changed by with before it starts.
func rigOn(t *testing.T, m acq.Memory, p bus.Bus, im acq.ImageSwitcher, with ...func(*composition)) *recordRig {
	t.Helper()
	b := acq.New(acq.Config{Memory: m, Panel: p})
	b.SetImages(im)
	c := &composition{acq: b, codes: board.NewModelCodes(nil)}
	c.fe = analog.New(nullSPI{}, func(time.Duration) {}, nil)
	c.fe.OnOffset(func(ch int, code uint16) {
		c.codes.SetOffsetDAC(ch, code)
		b.StageOffsetDAC(ch, code)
	})
	c.afe = &modelAnalog{FrontEnd: c.fe}
	c.levels = board.New(c.codes, c.afe)
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	b.SetProfile(prof)
	b.SetFrontEnd(&ownerAnalog{FrontEnd: c.fe, a: c.afe})
	b.SetLevelGrid(c.levels.TrigLevelGrid)
	b.ProbeImage(t.Logf)
	for _, f := range with {
		f(c)
	}
	o := c.options()
	handler, envs := make(chan http.Handler, 1), make(chan *scopeapp.Env, 1)
	o.Logf, o.Mark = t.Logf, func(string) {}
	o.MemoryLimit, o.SCPIHost, o.Listen = 0, host.Config{}, ""
	o.Display.Open = nil
	o.Serve = func(h http.Handler) { handler <- h }
	o.Started = func(e *scopeapp.Env) { envs <- e }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- scopeapp.Run(ctx, b, o) }()
	var env *scopeapp.Env
	select {
	case env = <-envs:
	case err := <-done:
		cancel()
		t.Fatal(err)
	}
	env.Records.Poison()
	srv := httptest.NewServer(<-handler)
	t.Cleanup(func() {
		srv.Close()
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		slotsKept(t, env)
	})
	return &recordRig{Env: env, t: t, url: srv.URL, c: c}
}

// slotsKept fails the test when a hold on a long record was forgotten or
// dropped twice.
func slotsKept(t *testing.T, env *scopeapp.Env) {
	t.Helper()
	runtime.GC()
	runtime.GC()
	time.Sleep(10 * time.Millisecond) // the collector's cleanups run beside
	if st := env.Records.Stats(); st.Lost != 0 || st.Twice != 0 {
		t.Errorf("holds on the long records: %d forgotten, %d dropped twice; last lost by %s", st.Lost, st.Twice, st.LostBy)
	}
}

// set changes the instrument's state.
func (r *recordRig) set(fn func(*instrument.State)) {
	r.t.Helper()
	if err := r.Model.Change(func(s *instrument.State) error { fn(s); return nil }); err != nil {
		r.t.Fatal(err)
	}
}

// seq is the newest frame's number.
func (r *recordRig) seq() (n uint64) {
	r.Frames.WithFrame(func(f *sample.Frame) {
		if f != nil {
			n = f.Seq
		}
	})
	return n
}

// after waits for a frame newer than seq that ok takes.
func (r *recordRig) after(seq uint64, what string, ok func(*sample.Frame) bool) {
	r.t.Helper()
	for end := time.Now().Add(90 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		done, last := false, ""
		r.Frames.WithFrame(func(f *sample.Frame) {
			if f != nil {
				done = f.Seq > seq && ok(f)
				last = fmt.Sprintf("frame %d: %d samples of %d, %g s/div, %q", f.Seq, f.Len(), f.Depth, f.Snapshot.TdivS, f.Cond.Filter)
			}
		})
		if done {
			return
		}
		if time.Now().After(end) {
			st := r.Model.Snapshot()
			r.t.Fatalf("no %s after %d; %s; running %v single %v shots %d, slots %+v held by %s; captures %d, coherent %d, false triggers %d, noise %v", what, seq, last, st.Running, st.Single, r.Model.Shots(), r.Records.Stats(), r.Records.Holders(), st.Frames, st.Coherent, st.FalseTriggers, st.NoiseTriggers)
		}
	}
}

func whole(f *sample.Frame) bool { return f.Depth > 0 && samplesOf(f) == f.Depth }

// samplesOf is the samples frame f holds, whichever channels are on.
func samplesOf(f *sample.Frame) int {
	for i := range f.Traces {
		if !f.Traces[i].Unread {
			return f.Traces[i].Valid
		}
	}
	return 0
}

// run runs until a few frames are new, stop and single until the whole record
// is on screen.
func (r *recordRig) run() {
	r.t.Helper()
	n := r.seq()
	r.Model.SetRunning(true)
	r.after(n+3, "live picture", func(*sample.Frame) bool { return true })
}

func (r *recordRig) stop() {
	r.t.Helper()
	n := r.seq()
	r.Model.SetRunning(false)
	r.after(n, "stopped record", whole)
}

func (r *recordRig) single() {
	r.t.Helper()
	n := r.seq()
	r.Model.SetSingle()
	r.after(n, "single record", whole)
}

func (r *recordRig) post(path, body string) string {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), http.MethodPost, r.url+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	return r.do(req)
}

func (r *recordRig) get(path string) string {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), http.MethodGet, r.url+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.do(req)
}

func (r *recordRig) do(req *http.Request) string {
	r.t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK {
		r.t.Fatalf("%s: %d %v %.200s", req.URL.Path, res.StatusCode, err, b)
	}
	return string(b)
}
