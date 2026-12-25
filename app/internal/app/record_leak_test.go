// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// Nothing done over a stopped record of the longest kind forgets the memory it
// lies in: the collector finds no slot to give back after any of these.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-001
func TestNoActionForgetsAStoppedRecord(t *testing.T) {
	r := newRecordRig(t, sine)
	record := func(cut bool) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.url+"/api/record.bin?sample_s=2e-9&wait_ms=20000", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if !cut {
			if n, err := io.Copy(io.Discard, res.Body); err != nil || n < 1<<20 {
				t.Errorf("record of %d bytes: %v", n, err)
			}
		}
		_ = res.Body.Close()
	}
	trig := func(typ int) func() {
		return func() {
			r.Model.SetTrigType(typ)
			for end := time.Now().Add(30 * time.Second); r.Model.Snapshot().TrigType != typ; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("no trigger type %d", typ)
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	for _, s := range []struct {
		name string
		do   func()
	}{
		{"pulse trigger", trig(1)}, // its own image: the load ends the record
		{"edge trigger again", trig(0)},
		{"default setup", func() {
			trig(1)()
			r.run()
			r.stop()
			r.post("/api/panel", `{"button":"defaultsetup"}`)
			time.Sleep(200 * time.Millisecond)
		}},
		{"roll", func() {
			n := r.seq()
			r.Model.SetRunning(true)
			r.set(func(s *instrument.State) { s.TimeDivS = 100e-3 })
			r.after(n, "roll", func(f *sample.Frame) bool { return f.Flags.Has(sample.Roll) || f.Snapshot.TdivS >= 100e-3 })
		}},
		{"record read and left", func() { r.run(); record(false) }},
		{"record cut off", func() { r.run(); record(true) }},
		{"picture", func() { r.get("/api/screen.png") }},
	} {
		r.deepRecord(1)
		r.stop()
		before := r.Records.Stats()
		s.do()
		r.deepRecord(1)
		slotsKept(t, r.Env)
		if st := r.Records.Stats(); st.Lost != before.Lost {
			t.Errorf("%s: forgot %d", s.name, st.Lost-before.Lost)
		}
	}
}
