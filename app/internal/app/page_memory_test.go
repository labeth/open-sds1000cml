// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/simboard"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/scopeapp"
	"github.com/labeth/open-dso-core/scpi/host"
	"github.com/labeth/open-dso-core/siggen"
	"github.com/labeth/open-dso-core/webserver/wire"
	scope "github.com/labeth/open-sds1000cml/app"
)

// pageRig is this scope's application as Run composes it (options), over a
// simulated board, its web server on a port of this computer.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-167
func pageRig(t *testing.T) (*scopeapp.Env, string) {
	t.Helper()
	return pageRigOn(t, nil)
}

// pageRigOn is pageRig over the board on makes of the simulated one.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-167
func pageRigOn(t *testing.T, on func(*simboard.Board) hal.Board) (*scopeapp.Env, string) {
	t.Helper()
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	prof.RawAccess.WholeMost = prof.RawAccess.MaxDepth // a stop reads the whole record as samples, as this scope's own board does
	bank := siggen.NewBank(2)
	if err := bank.Set(0, "sine,1e3,3,0"); err != nil {
		t.Fatal(err)
	}
	sim, err := simboard.New(simboard.Config{Profile: prof, Signals: bank, Depth: prof.MaxDepth})
	if err != nil {
		t.Fatal(err)
	}
	var b hal.Board = sim
	if on != nil {
		b = on(sim)
	}
	o := deviceComposition(t).options()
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
	srv := httptest.NewServer(<-handler)
	t.Cleanup(func() {
		srv.Close()
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		slotsKept(t, env)
	})
	return env, srv.URL
}

// deepest stops the scope on its longest record and gives its samples.
// TRLC-LINKS: REQ-SDS-164
func deepest(t *testing.T, env *scopeapp.Env) (n int) {
	t.Helper()
	settle := func(what string, ok func(*sample.Frame) bool) {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			done := false
			env.Frames.WithFrame(func(f *sample.Frame) { done = f != nil && f.Seq != 0 && ok(f) })
			if done {
				return
			}
			if time.Now().After(end) {
				env.Frames.WithFrame(func(f *sample.Frame) {
					t.Fatalf("no %s; the newest frame has %d values, depth %d", what, f.Len(), f.Depth)
				})
			}
		}
	}
	env.Model.SetTdiv(500e-6)
	settle("frame at 500 us/div", func(f *sample.Frame) bool { return f.Snapshot.TdivS == 500e-6 })
	env.Model.SetRunning(false)
	settle("whole stopped record", func(f *sample.Frame) bool { return f.Len() >= 1<<19 })
	env.Frames.WithFrame(func(f *sample.Frame) { n = f.Len() })
	return n
}

// record reads one reply of the page's poll in 32 KB pieces, as a browser takes
// it, and compares channel 1's words with the frame the scope holds. It keeps
// nothing of the record: the test's own memory must not hide the scope's.
// TRLC-LINKS: REQ-SDS-164
func record(t *testing.T, env *scopeapp.Env, url string) (bytes int) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Error(err)
		return 0
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return 0
	}
	defer func() { _ = res.Body.Close() }()
	var pre [8]byte
	if _, err := io.ReadFull(res.Body, pre[:]); err != nil || string(pre[:4]) != "DSF2" {
		t.Errorf("reply %q: %v", pre, err)
		return 0
	}
	hl := int(binary.LittleEndian.Uint32(pre[4:]))
	head := make([]byte, (8+hl+7)&^7-8)
	if _, err := io.ReadFull(res.Body, head); err != nil {
		t.Error(err)
		return 0
	}
	var h wire.FrameHeader
	if err := json.Unmarshal(head[:hl], &h); err != nil || len(h.Segs) == 0 {
		t.Errorf("header %s: %v", head[:hl], err)
		return 0
	}
	size := 1
	if h.Segs[0].Storage == "u16" {
		size = 2
	}
	bytes = 8 + len(head)
	buf := make([]byte, 32<<10)
	for at := 0; ; {
		k, err := io.ReadFull(res.Body, buf)
		env.Frames.WithFrame(func(f *sample.Frame) {
			for i := at; i < at+k && i/size < h.Segs[0].N; i += size {
				var got, want int
				if size == 2 {
					got, want = int(binary.LittleEndian.Uint16(buf[i-at:])), int(f.Precision(0)[i/size])
				} else {
					got, want = int(buf[i-at]), int(f.Codes8(0)[i])
				}
				if got != want {
					t.Errorf("sample %d reads %d, the scope holds %d", i/size, got, want)
					return
				}
			}
		})
		at, bytes = at+k, bytes+k
		if err != nil {
			if err != io.EOF && err != io.ErrUnexpectedEOF {
				t.Error(err)
			}
			break
		}
	}
	if int64(bytes) != res.ContentLength {
		t.Errorf("%d bytes of %d", bytes, res.ContentLength)
	}
	return bytes
}

// Pages on the longest record the scope holds, all its samples true, cost the
// scope no memory in the record's proportion: neither the poll of the page nor
// the raw feed of its tools. One poll took five copies of the record, and the
// unit, 125 MB in all, ended on one of them.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-001
func TestPagesOnTheLongestRecordCostLittleMemory(t *testing.T) {
	env, url := pageRig(t)
	n := deepest(t, env)
	const clients, polls, most = 3, 3, 1 << 20
	for _, q := range []string{"/api/frame.bin?since=0&cols=2048&full=1", "/api/frame.bin?raw=1"} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		sizes := make([]int, clients)
		var wg sync.WaitGroup
		for c := range clients {
			wg.Go(func() {
				for range polls {
					sizes[c] = record(t, env, url+q)
				}
			})
		}
		wg.Wait()
		runtime.ReadMemStats(&after)
		if least := slices.Min(sizes); least < 2*n {
			t.Errorf("%s: %d bytes for a record of %d samples a channel", q, least, n)
		}
		each := (after.TotalAlloc - before.TotalAlloc) / (clients * polls)
		grown := int64(after.HeapSys) - int64(before.HeapSys)
		t.Logf("%s: %d samples, %d bytes a reply, %d allocated a reply, heap grown by %d", q, n, sizes[0], each, grown)
		if each > most {
			t.Errorf("%s: %d bytes allocated a reply, at most %d", q, each, most)
		}
		if grown > 2*clients*most {
			t.Errorf("%s: the heap grew by %d bytes, at most %d", q, grown, 2*clients*most)
		}
	}
}

// A stopped record is held once: the display, the page and SCPI read the
// engine's own, also after a control showed it again. Each reader's fan-out
// took two more copies of it, 24 MB of the unit's memory in the one-channel
// mode.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-001
func TestAStoppedRecordIsHeldOnce(t *testing.T) {
	env, _ := pageRig(t)
	n := deepest(t, env)
	array := func() (seq uint64, at *uint8) {
		env.Frames.WithFrame(func(f *sample.Frame) { seq, at = f.Seq, &f.Codes8(0)[0] })
		return seq, at
	}
	was, first := array()
	for i := range 3 {
		env.Model.SetTrigLevel(0.1 + 0.1*float64(i))
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			seq, at := array()
			if seq != was {
				if was = seq; at != first {
					t.Errorf("shown again, the record of %d samples is a copy", n)
				}
				break
			}
			if time.Now().After(end) {
				t.Fatal("the record is not shown again at a new level")
			}
		}
	}
}
