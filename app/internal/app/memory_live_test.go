// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"io"
	"net/http"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"testing"
	"time"

	scope "github.com/labeth/open-sds1000cml/app"
)

// peakLive is the most memory reachable while fn runs, in bytes, by collection
// after collection.
func peakLive(fn func()) uint64 {
	stop, peak := make(chan struct{}), make(chan uint64)
	go func() {
		s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		var most uint64
		for {
			runtime.GC()
			metrics.Read(s)
			most = max(most, s[0].Value.Uint64())
			select {
			case <-stop:
				peak <- most
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	fn()
	close(stop)
	return <-peak
}

// drain asks for path and keeps none of the answer.
func (r *recordRig) drain(path string) {
	r.t.Helper()
	res, err := http.Get(r.url + path) //nolint:gosec,noctx // the test's own server
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // read to its end
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		r.t.Fatal(err)
	}
}

// Nothing the user does at the longest record keeps more in memory than the
// table allows for.
// TRLC-LINKS: REQ-SDS-164
func TestTheScopeLivesInItsMemory(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	r := newRecordRig(t, sine)
	auto := func() {
		r.post("/api/panel", `{"workspace":"bus"}`)
		r.post("/api/panel", `{"button":"auto","for":"bus"}`)
		for r.UI.AutosetBusy() {
			time.Sleep(5 * time.Millisecond)
		}
		r.post("/api/panel", `{"workspace":"scope"}`)
	}
	for _, chans := range []int{2, 1} {
		for _, s := range []struct {
			name string
			do   func()
		}{
			{"longest record", func() { r.deepRecord(chans) }},
			{"stop", r.stop},
			{"single over a stopped record", r.single},
			{"page", func() { r.drain("/api/frame.bin?full=1&cols=2048") }},
			{"raw page", func() { r.drain("/api/frame.bin?raw=1") }},
			{"picture", func() { r.drain("/api/screen.png") }},
			{"SCPI waveform", func() { r.SCPI.Exec([]byte("C1:WF? DAT2\n")) }},
			{"auto in bus", func() { r.run(); auto() }},
			{"program's record", func() { r.deepRecord(chans); r.drain("/api/record.bin?sample_s=1e-6&wait_ms=20000") }},
		} {
			live, most := peakLive(s.do), worstMemory()
			t.Logf("%d channels, %s: %.1f MB live", chans, s.name, float64(live)/(1<<20))
			if live > uint64(most) { //nolint:gosec // G115: a sum of sizes
				t.Errorf("%d channels, %s: %d bytes live, the table has %d", chans, s.name, live, most)
			}
		}
	}
}

// The memory table is the profile's: its deepest record fits a memory, and the
// worst sum with the garbage the collector lets lie is within the limit.
// TRLC-LINKS: REQ-SDS-164
func TestTheMemoryTableIsTheProfiles(t *testing.T) {
	if o := deviceComposition(t).options(); o.GCPercent != gcPercent || o.MemoryLimit != appMemoryLimit {
		t.Errorf("the app runs with %d%% garbage and a limit of %d", o.GCPercent, o.MemoryLimit)
	}
	p, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	if p.Budget.RecordSlots != recordSlots || p.Budget.RecordSlot != recordSamples {
		t.Errorf("the profile has %d memories of %d samples, the table %d of %d", p.Budget.RecordSlots, p.Budget.RecordSlot, recordSlots, recordSamples)
	}
	// both channels' samples of the longest record, or one channel's of twice it
	if deepest := 2 * p.MaxDepth; deepest > recordSamples {
		t.Errorf("a record of %d samples does not fit %d", deepest, recordSamples)
	}
	if w := worstMemory(); w+w*gcPercent/100 > appMemoryLimit {
		t.Errorf("%d bytes at the worst and %d%% of garbage are over %d", w, gcPercent, appMemoryLimit)
	}
}
