// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/framecalc"
	scope "github.com/labeth/open-sds1000cml/app"
)

// measuredExactly runs test t in a process of its own whose collector stops the
// program while it marks, and reports whether this is that process. Marking
// beside the program counts all that is allocated meanwhile as reachable: on a
// loaded computer garbage by the megabyte.
func measuredExactly(t *testing.T) bool {
	t.Helper()
	const exact = "gcstoptheworld=1"
	if strings.Contains(os.Getenv("GODEBUG"), exact) {
		return true
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=0")
	cmd.Env = append(os.Environ(), "GODEBUG="+exact)
	out, err := cmd.CombinedOutput()
	for line := range strings.Lines(string(out)) {
		if strings.Contains(line, "_test.go:") {
			t.Log(strings.TrimSpace(line))
		}
	}
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" ") {
		t.Errorf("measured in a process of its own: %v", err)
	}
	return false
}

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
			case <-time.After(5 * time.Millisecond):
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
	res, err := http.Get(r.url + path) //nolint:noctx // the test's own server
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
	if !measuredExactly(t) {
		return
	}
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
			if live > uint64(most) {
				t.Errorf("%d channels, %s: %d bytes live, the table has %d", chans, s.name, live, most)
			}
		}
	}
}

// The same of the views that work on a stopped longest record, on lines that
// change every 10 ns: the most edges a record can have a decoder keep.
// TRLC-LINKS: REQ-SDS-164
func TestTheViewsLiveInTheirMemory(t *testing.T) {
	if !measuredExactly(t) {
		return
	}
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	r := newRecordRig(t, func(_ uint32, ns float64) float64 {
		if math.Mod(math.Abs(ns), 20) < 10 {
			return 40
		}
		return -40
	})
	workspace := func(w string) { r.post("/api/panel", fmt.Sprintf(`{"workspace":%q}`, w)) }
	set := func(row string, v int) { r.post("/api/sheets/set", fmt.Sprintf(`{"row":%q,"value":%d}`, row, v)) }
	bus := func(proto int) func() {
		return func() { workspace("bus"); set("bus.protocol", proto) }
	}
	for _, chans := range []int{2, 1} {
		r.deepRecord(chans)
		r.stop()
		for _, s := range []struct {
			name string
			do   func()
		}{
			{"UART", func() { bus(framecalc.ProtoUART)(); set("bus.baud", 115200) }},
			{"UART inverted", func() { set("bus.line", 1) }},
			{"I2C", bus(framecalc.ProtoI2C)},
			{"SPI", bus(framecalc.ProtoSPI)},
			{"CAN", bus(framecalc.ProtoCAN)},
			{"Manchester", bus(framecalc.ProtoManchester)},
			{"no bus", bus(framecalc.ProtoOff)},
			{"spectrum", func() { workspace("spectrum") }},
			{"measurements", func() { workspace("measure") }},
			{"compare", func() { workspace("compare") }},
			{"scope", func() { workspace("scope") }},
		} {
			live := peakLive(func() {
				s.do()
				time.Sleep(500 * time.Millisecond) // the view's own work runs beside
				r.drain("/api/screen.png")
				time.Sleep(500 * time.Millisecond)
			})
			// the records' memories not made yet count as well
			live += uint64((recordSlots - r.Records.Stats().Made) * recordSamples * bytesPerSample)
			t.Logf("%d channels, %s: %.1f MB live with every record", chans, s.name, float64(live)/(1<<20))
			if live > uint64(worstMemory()) {
				t.Errorf("%d channels, %s: %d bytes live, the table has %d", chans, s.name, live, worstMemory())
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
	if n := p.Budget.DepthCaps["superres_bins"]; n == 0 || n*40 > 7<<20 {
		t.Errorf("a super-resolution of %d bins of 40 bytes does not fit its line", n)
	}
	// both channels' samples of the longest record, or one channel's of twice it
	if deepest := 2 * p.MaxDepth; deepest > recordSamples {
		t.Errorf("a record of %d samples does not fit %d", deepest, recordSamples)
	}
	if w := worstMemory(); w+w*gcPercent/100 > appMemoryLimit {
		t.Errorf("%d bytes at the worst and %d%% of garbage are over %d", w, gcPercent, appMemoryLimit)
	}
}
