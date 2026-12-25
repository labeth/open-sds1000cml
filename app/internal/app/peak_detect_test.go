// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// Peak detect is in effect where every sample is stored. At a decimated
// timebase, whose triggered records of this scope have no extremes, it is said
// not to be available, once and with the reason; the page's status and the
// touch layout's choice have Normal then, which is what is recorded; the
// choice comes back with a faster timebase.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-010
func TestPeakDetectWhereThereIsNone(t *testing.T) {
	r := newRecordRig(t, noisy)
	said := make(chan string, 100)
	r.Model.OnRefused(func(err error) { said <- err.Error() })
	type status struct {
		Why string `json:"peak_why"`
	}
	why := func(want bool) string {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			var s status
			if err := json.Unmarshal([]byte(r.get("/api/status")), &s); err != nil {
				t.Fatal(err)
			}
			if (s.Why != "") == want {
				return s.Why
			}
			if time.Now().After(end) {
				t.Fatalf("the status says %q", s.Why)
			}
		}
	}
	r.set(func(s *instrument.State) {
		s.Mode, s.TimeDivS, s.Sweep, s.Running = hal.PeakDetect, 100e-6, hal.NormalSweep, true
	})
	r.run()
	why(false)
	if len(said) != 0 {
		t.Fatalf("at full rate: %q", <-said)
	}
	for _, tdiv := range []float64{500e-6, 5e-3, 50e-3} {
		r.set(func(s *instrument.State) { s.TimeDivS = tdiv })
		if w := why(true); !strings.HasPrefix(w, "not available at 500 us/div and slower") {
			t.Errorf("%g s/div: %q", tdiv, w)
		}
		r.after(r.seq()+3, "picture", func(f *sample.Frame) bool { return f.Snapshot.TdivS == tdiv })
	}
	if len(said) != 1 {
		t.Errorf("said %d times", len(said))
	}
	r.set(func(s *instrument.State) { s.TimeDivS = 100e-6 })
	why(false)
	if m := r.Model.Snapshot().AcqMode; m != 3 {
		t.Errorf("back at the full rate the mode is %d", m)
	}
}
