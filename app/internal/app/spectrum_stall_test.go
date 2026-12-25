// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"math"
	"net/http"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// spent is the processor time this process has used.
func spent() time.Duration {
	var u syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil {
		return 0
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// The bench's freeze, on one core under the unit's memory limit: SPECTRUM of a
// stopped record, V/div after V/div and the screen read back, a page open. No
// work holds the core from who else wants it: between two turns of a goroutine
// that wants one all the time the program works less than a second (processor
// time: the computer's own load does not count).
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-167
func TestNothingHoldsTheCoreInAStoppedSpectrum(t *testing.T) {
	r := newRecordRig(t, func(_ uint32, ns float64) float64 { // 1 kHz square
		if math.Mod(ns+1e9, 1e6) < 5e5 {
			return 60
		}
		return -20
	})
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(appMemoryLimit))
	defer debug.SetGCPercent(debug.SetGCPercent(gcPercent))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var worst atomic.Int64
	go func() {
		for last := spent(); ctx.Err() == nil; {
			time.Sleep(20 * time.Millisecond)
			now := spent()
			worst.Store(max(worst.Load(), int64(now-last)))
			last = now
		}
	}()
	go func() {
		for ctx.Err() == nil {
			r.ask(ctx, http.MethodGet, "/api/frame.bin?since=0&cols=1400&full=1", "", 0)
			time.Sleep(50 * time.Millisecond)
		}
	}()
	set := func(row, v string) { r.post("/api/panel", `{"set":{"row":"`+row+`","text":"`+v+`"}}`) }
	r.post("/api/panel", `{"button":"defaultsetup"}`)
	r.post("/api/panel", `{"workspace":"spectrum"}`)
	set("trig.level", "1.6V")
	r.run()
	r.stop()
	for _, v := range []string{"2V", "500mV", "2V", "1V"} {
		n := r.seq()
		set("ch1.vdiv", v)
		r.after(n, "record at the new scale", whole)
		if b := r.get("/api/screen.png"); len(b) < 1000 {
			t.Errorf("at %s: a picture of %d bytes", v, len(b))
		}
	}
	w := time.Duration(worst.Load())
	t.Logf("the most work between two turns: %v", w.Round(time.Millisecond))
	if w > time.Second {
		t.Errorf("the core was held for %v of work", w)
	}
}
