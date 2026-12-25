// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// steady is a 10 kHz sine of 50 codes, the same in every record.
func steady(_ uint32, ns float64) float64 { return 50 * math.Sin(2*math.Pi*ns/1e5) }

// channelOff stops r on the longest record with channel off switched off and
// shows every workspace's every view of it, with the channel off and switched
// on again, which the stopped record holds nothing of all the same (the X-Y
// view does that by itself): view is given each one's name, its LCD picture
// and its page reply.
func (r *recordRig) channelOff(off int, view func(name string, lcd, page []byte)) {
	r.t.Helper()
	on := 1 - off
	r.Model.SetRunning(true)
	n := r.seq()
	other := func(shown bool) {
		r.set(func(s *instrument.State) { s.Channels[on].On, s.Channels[off].On = true, shown })
	}
	r.set(func(s *instrument.State) {
		s.TimeDivS, s.DelayS = 100e-6, 0
		s.Channels[on].On, s.Channels[off].On = true, false
		st := &s.Trigger.Active().Stages[0]
		st.Source.Index = on
	})
	r.after(n, "frame of one channel", func(f *sample.Frame) bool { return f.Snapshot.TdivS == 100e-6 && f.Depth == 2<<20 })
	r.stop()
	for _, ws := range []string{"scope", "bus", "spectrum", "measure", "compare"} {
		seen := map[string]bool{}
		body := fmt.Sprintf(`{"workspace":%q}`, ws)
		for {
			var at struct{ View string }
			if err := json.Unmarshal([]byte(r.post("/api/panel", body)), &at); err != nil {
				r.t.Fatal(err)
			}
			if seen[at.View] {
				break
			}
			seen[at.View] = true
			for _, shown := range []bool{false, true} {
				other(shown)
				view(fmt.Sprintf("%s %s, shown %v", ws, at.View, shown), []byte(r.get("/api/screen.png")), []byte(r.get("/api/frame.bin?full=1&cols=2048")))
			}
			body = `{"again":true}`
		}
		if len(seen) < 2 {
			r.t.Errorf("%s has only the views %v", ws, seen)
		}
	}
	r.post("/api/panel", `{"workspace":"scope"}`)
	other(false)
	r.run() // the stacking view ran on its own
	r.stop()
}

// A stopped record of one channel is shown in every view, stored as a
// reference, read by SCPI, by a program and by the phone's page, with either
// channel the one that is off, and nothing of that one is held or shown.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-293, REQ-SDS-040
func TestEveryViewWithAChannelOff(t *testing.T) {
	r := newRecordRig(t, steady)
	for off := range 2 {
		on := 1 - off
		views := 0
		r.channelOff(off, func(name string, lcd, page []byte) {
			views++
			if !bytes.HasPrefix(lcd, []byte("\x89PNG")) || len(page) < 2<<20 && !strings.Contains(name, "Stacking") { // that one is live
				t.Errorf("C%d off, %s: a picture of %d bytes, a page of %d", off+1, name, len(lcd), len(page))
			}
		})
		if views < 20 {
			t.Errorf("C%d off: only %d views", off+1, views)
		}
		r.Frames.WithFrame(func(f *sample.Frame) {
			if tr := &f.Traces[off]; !tr.Absent() || tr.Precision != nil {
				t.Errorf("C%d off: %d codes and %d words held", off+1, len(tr.Codes8), len(tr.Precision))
			}
			if got := len(f.Codes8(on)); got != 2<<20 {
				t.Errorf("C%d on: %d samples", on+1, got)
			}
		})
		var refs struct {
			Refs []struct {
				Has    bool
				C1, C2 []int
			}
		}
		if err := json.Unmarshal([]byte(r.post("/api/refs", fmt.Sprintf(`{"slot":"A","op":%q}`, []string{"store", "replace"}[off]))), &refs); err != nil {
			t.Fatal(err)
		}
		if a := refs.Refs[0]; !a.Has || len([2][]int{a.C1, a.C2}[on]) == 0 || len([2][]int{a.C1, a.C2}[off]) != 0 {
			t.Errorf("C%d off: reference A (%v) holds %d and %d columns", off+1, a.Has, len(a.C1), len(a.C2))
		}
		if got := r.SCPI.Exec(fmt.Appendf(nil, "C%d:WF? DAT2\n", on+1)); len(got) < 1000 {
			t.Errorf("C%d on: SCPI gives %d bytes: %.60q", on+1, len(got), got)
		}
		if got := string(r.SCPI.Exec(fmt.Appendf(nil, "C%d:PAVA? PKPK\n", on+1))); !strings.Contains(got, "PKPK,") || strings.Contains(got, "****") {
			t.Errorf("C%d on: measures %q", on+1, got)
		}
		_ = r.SCPI.Exec(fmt.Appendf(nil, "C%d:WF? DAT2\n", off+1)) // whatever a channel that is off answers
		if got := r.get("/remote"); len(got) < 1000 {
			t.Errorf("the phone's page is %d bytes", len(got))
		}
		r.get("/api/status")
		r.run()
		if got := r.get("/api/record.bin?sample_s=1e-6&wait_ms=20000"); len(got) < 1000 {
			t.Errorf("C%d off: a program's record of %d bytes", off+1, len(got))
		}
		var mem struct {
			Panics uint64 `json:"handler_panics"`
		}
		if err := json.Unmarshal([]byte(r.get("/debug/memory")), &mem); err != nil || mem.Panics != 0 {
			t.Errorf("C%d off: %d handlers panicked, %v", off+1, mem.Panics, err)
		}
	}
}
