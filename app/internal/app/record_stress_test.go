// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/sample"
)

// ask sends a request whose answer does not matter, left after cut bytes (0:
// read to its end).
func (r *recordRig) ask(ctx context.Context, method, path, body string, cut int64) {
	req, err := http.NewRequestWithContext(ctx, method, r.url+path, strings.NewReader(body))
	if err != nil {
		r.t.Error(err)
		return
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return // the test's end, or the asker's own
	}
	defer func() { _ = res.Body.Close() }()
	if cut > 0 {
		_, _ = io.CopyN(io.Discard, res.Body, cut)
		return
	}
	_, _ = io.Copy(io.Discard, res.Body)
}

// stressActions are the settings and keys of the bench's killing combination,
// weighted to the longest record and to what ends a stopped one.
var stressActions = []string{
	`{"button":"run"}`, `{"button":"run"}`, `{"button":"run"}`, `{"button":"single"}`, `{"button":"single"}`,
	`{"button":"auto"}`, `{"button":"defaultsetup"}`, `{"button":"math"}`, `{"button":"ref"}`, `{"button":"menu"}`,
	`{"workspace":"bus"}`, `{"workspace":"scope"}`, `{"workspace":"spectrum"}`, `{"workspace":"measure"}`,
	`{"set":{"row":"trig.type","text":"Pulse"}}`, `{"set":{"row":"trig.type","text":"Serial"}}`, `{"set":{"row":"trig.type","text":"Edge"}}`,
	`{"set":{"row":"trig.mode","text":"Normal"}}`, `{"set":{"row":"trig.mode","text":"Auto"}}`,
	`{"set":{"row":"bus.protocol","text":"UART"}}`, `{"set":{"row":"bus.protocol","text":"SPI"}}`, `{"set":{"row":"bus.protocol","text":"Off"}}`,
	`{"set":{"row":"ch2.on","text":"On"}}`, `{"set":{"row":"ch2.on","text":"Off"}}`, `{"set":{"row":"ch1.vdiv","text":"200mV"}}`, `{"set":{"row":"ch1.vdiv","text":"1V"}}`,
	`{"set":{"row":"time.tdiv","text":"100us"}}`, `{"set":{"row":"time.tdiv","text":"100us"}}`, `{"set":{"row":"time.tdiv","text":"200us"}}`, `{"set":{"row":"time.tdiv","text":"50us"}}`,
	`{"set":{"row":"time.tdiv","text":"5ms"}}`, `{"set":{"row":"time.tdiv","text":"10us"}}`, `{"set":{"row":"time.zoom","text":"5x"}}`, `{"set":{"row":"time.zoom","text":"Off"}}`,
	`{"set":{"row":"acq.mode","text":"ERes"}}`, `{"set":{"row":"acq.mode","text":"Average"}}`, `{"set":{"row":"acq.mode","text":"Normal"}}`,
	`{"knob":"hpos","dir":1,"steps":1}`, `{"knob":"triglevel","dir":-1,"steps":1}`, `{"knob":"position","dir":1,"steps":1}`,
}

// The killing combination all at once: two that press and set, a page, a
// program that takes records and leaves half of them, and the screen read
// back. However they meet, no record's memory is forgotten or given back
// twice, and at rest nobody holds any.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-001
func TestNoRecordIsForgottenUnderTheKillingCombination(t *testing.T) {
	const presses = 600
	r := newRecordRig(t, sine)
	r.deepRecord(1)
	ctx, end := context.WithCancel(t.Context())
	defer end()
	var pressing, asking sync.WaitGroup
	for who := range uint64(2) {
		rnd := rand.New(rand.NewPCG(who, 7))
		pressing.Go(func() {
			for range presses / 2 {
				a := stressActions[rnd.IntN(len(stressActions))]
				r.ask(ctx, http.MethodPost, "/api/panel", a, 0)
				time.Sleep(time.Duration(rnd.IntN(60)) * time.Millisecond)
			}
		})
	}
	loop := func(seed uint64, fn func(rnd *rand.Rand)) {
		rnd := rand.New(rand.NewPCG(seed, 7))
		asking.Go(func() {
			for ctx.Err() == nil {
				fn(rnd)
				time.Sleep(time.Duration(rnd.IntN(30)) * time.Millisecond)
			}
		})
	}
	loop(11, func(rnd *rand.Rand) {
		r.ask(ctx, http.MethodGet, "/api/frame.bin?since=0&cols=800&full=1", "", int64(rnd.IntN(2))*100_000)
	})
	loop(12, func(rnd *rand.Rand) {
		r.ask(ctx, http.MethodGet, "/api/record.bin?sample_s=2e-9&wait_ms=300", "", int64(rnd.IntN(2))*100_000)
	})
	loop(13, func(rnd *rand.Rand) { // one that gives up while its record is waited for or sent
		short, leave := context.WithTimeout(ctx, time.Duration(rnd.IntN(200))*time.Millisecond)
		defer leave()
		r.ask(short, http.MethodGet, "/api/record.bin?sample_s=2e-9&wait_ms=2000", "", 0)
	})
	loop(14, func(*rand.Rand) { r.ask(ctx, http.MethodGet, "/api/screen.png", "", 0) })
	pressing.Wait()
	end()
	asking.Wait()
	st := r.Records.Stats()
	t.Logf("%+v", st)
	if st.Made == 0 {
		t.Error("no long record was read: the test shows nothing")
	}
	slotsKept(t, r.Env)
	// at rest: a short record running, nobody holds a long one
	press := func() string { return r.post("/api/panel", `{"button":"defaultsetup","remote":true}`) }
	if out := press(); !strings.Contains(out, "factory settings") { // a second press right after the last one's undoes it
		if again := press(); !strings.Contains(again, "factory settings") {
			t.Fatalf("no Default Setup: %s, then %s", out, again)
		}
	}
	n := r.seq()
	r.after(n+3, "short record", func(f *sample.Frame) bool { return !f.Store.Held() })
	for until := time.Now().Add(30 * time.Second); r.Records.Stats().InUse != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("at rest %+v, held by %s", r.Records.Stats(), r.Records.Holders())
		}
	}
}
