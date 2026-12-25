// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"encoding/json"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// A level the signal only touches, at its bottom or at its top, has the board
// trigger on its converters' spread and every capture dropped. NORMAL and an
// armed SINGLE then say why nothing comes, on the screen and to the page, on
// either side; a level in the signal ends it.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-010
func TestRejectedTriggersSayWhy(t *testing.T) {
	var rail atomic.Int64 // the codes the signal rests at about the trigger; 0: a sine through the level
	r := newRecordRig(t, func(_ uint32, ns float64) float64 {
		if c := rail.Load(); c != 0 {
			return float64(c)
		}
		return 50 * math.Sin(2*math.Pi*ns/1e3)
	})
	says := func(want bool, when string) {
		t.Helper()
		const text = "Trigger level at the signal's edge: move it into the signal"
		var st struct {
			Rejected bool `json:"trig_rejected"`
			Panel    struct{ Notice string }
		}
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			st.Rejected, st.Panel.Notice = false, ""
			if err := json.Unmarshal([]byte(r.get("/api/status")), &st); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(st.Panel.Notice, text) == want && st.Rejected == want {
				return
			}
		}
		t.Fatalf("%s: the screen says %q, the page is told %v", when, st.Panel.Notice, st.Rejected)
	}
	for _, side := range []struct {
		name  string
		codes int64
		level float64 // divisions
	}{{"bottom", -50, -1.7}, {"top", 50, 2.3}} {
		for _, single := range []bool{false, true} {
			name := side.name
			r.set(func(s *instrument.State) {
				s.Channels[0].VoltsDiv, s.Channels[0].OffsetV = 1, 0
				s.TimeDivS, s.DelayS, s.Sweep, s.Running = 1e-6, 0, hal.NormalSweep, true
			})
			r.Model.SetTrigLevel(0)
			rail.Store(0)
			r.run()
			says(false, name+", the level in the signal")
			rail.Store(side.codes)
			r.Model.SetTrigLevel(side.level)
			if single {
				name += ", single"
				r.Model.SetSingle()
			}
			says(true, name)
			if single { // the first good trigger ends it
				n := r.seq()
				rail.Store(0)
				r.Model.SetTrigLevel(0)
				r.after(n, "single once the level is right", func(*sample.Frame) bool { return !r.Model.State().Running })
			}
		}
	}
}
