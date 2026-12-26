// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// sine is a 1 kHz sine rising through its middle at the trigger, of another
// amplitude (40 to 46 codes) in every record.
func sine(id uint32, ns float64) float64 { return float64(40+id%7) * math.Sin(2*math.Pi*ns/1e6) }

// deepRecord runs on the longest record of chans channels, the trigger mid-screen
// (a bus search leaves it off the screen).
func (r *recordRig) deepRecord(chans int) {
	r.t.Helper()
	r.Model.SetRunning(true)
	n := r.seq()
	r.set(func(s *instrument.State) {
		s.TimeDivS, s.DelayS, s.Channels[0].On, s.Channels[1].On = 100e-6, 0, true, chans == 2
	})
	r.after(n, "frame of the longest record", func(f *sample.Frame) bool { return f.Snapshot.TdivS == 100e-6 && f.Depth == 2<<20/chans })
}

// With every long record's memory held, a stop does not take more: it shows
// the screen's envelope and says who holds the memory, and the whole record
// once a slot is free. A record held reads the same to its end.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-001
func TestAStopWithoutMemoryShowsTheEnvelope(t *testing.T) {
	r := newRecordRig(t, sine)
	refused := make(chan string, 16)
	r.Model.OnRefused(func(err error) { refused <- err.Error() })
	r.deepRecord(1)
	var held []*sample.Frame
	var release []func()
	var first [][]uint8
	for range 3 {
		r.single()
		f, done := r.Frames.Hold(whole)
		if f == nil {
			t.Fatal("no whole record to hold")
		}
		held, release = append(held, f), append(release, done)
		first = append(first, append([]uint8(nil), f.Codes8(0)...))
	}
	n := r.seq()
	r.Model.SetSingle()
	r.after(n+1, "envelope", func(f *sample.Frame) bool { return f.Content == sample.PeakPairs && !r.Model.Snapshot().Running })
	select {
	case msg := <-refused:
		if !strings.Contains(msg, "download by a web page") {
			t.Errorf("notice %q", msg)
		}
	case <-time.After(30 * time.Second):
		t.Error("nothing said")
	}
	n = r.seq()
	for i, f := range held {
		if string(f.Codes8(0)) != string(first[i]) {
			t.Errorf("held record %d changed", i)
		}
	}
	release[1]()
	r.after(n, "whole record once a slot is free", whole)
	release[0]()
	release[2]()
	if st := r.Records.Stats(); st.Made != 3 || st.Refuse == 0 {
		t.Errorf("%+v", st)
	}
}

// recordSized is the least bytes of an allocation in a long record's
// proportion: half a channel's codes at the shortest longest record. The
// runtime's profile counts every allocation of this size.
const recordSized = 1 << 19

// bigAllocs is the allocations of recordSized and more so far, by where, but
// the slots themselves (at most the profile's).
func bigAllocs() map[[32]uintptr]int64 {
	runtime.GC() // the profile is complete up to the collection before the last
	runtime.GC()
	recs := make([]runtime.MemProfileRecord, 1000)
	for {
		n, ok := runtime.MemProfile(recs, true)
		if ok {
			recs = recs[:n]
			break
		}
		recs = make([]runtime.MemProfileRecord, 2*n)
	}
	out := map[[32]uintptr]int64{}
	for i := range recs {
		r := &recs[i]
		if r.AllocObjects == 0 || r.AllocBytes/r.AllocObjects < recordSized {
			continue
		}
		// a slot made at its first use is no allocation of a capture's, and
		// the list above, long after many tests, none of the scope's
		if at := where(r.Stack0); !strings.Contains(at, "sample.(*Slots).Take:") && !strings.Contains(at, "app.bigAllocs:") {
			out[r.Stack0] += r.AllocObjects
		}
	}
	return out
}

// where names an allocation's innermost callers.
func where(stack [32]uintptr) string {
	var s strings.Builder
	fs := runtime.CallersFrames(stack[:])
	for k, more := 0, true; more && k < 5; {
		var f runtime.Frame
		if f, more = fs.Next(); f.Function != "" && !strings.HasPrefix(f.Function, "runtime.") {
			fmt.Fprintf(&s, " < %s:%d", f.Function[strings.LastIndex(f.Function, "/")+1:], f.Line)
			k++
		}
	}
	return s.String()
}

// Once warm, nothing the user does at the longest record allocates memory in
// the record's proportion.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-001
func TestACaptureAllocatesNoRecord(t *testing.T) {
	r := newRecordRig(t, sine)
	for _, chans := range []int{2, 1} {
		r.deepRecord(chans)
		steps := []struct {
			name string
			do   func()
		}{
			{"run", r.run},
			{"stop", r.stop},
			{"single", r.single},
			{"single over a stopped record", r.single},
			{"reference", func() { r.post("/api/refs", `{"slot":"A","op":"store"}`) }},
			{"page", func() { r.get("/api/frame.bin?since=0&cols=800") }},
			{"depth change", func() {
				r.run()
				n := r.seq()
				r.set(func(s *instrument.State) { s.TimeDivS = 20e-6 })
				r.after(n, "shorter record", func(f *sample.Frame) bool { return f.Snapshot.TdivS == 20e-6 })
				r.deepRecord(chans)
				r.stop()
			}},
			{"channel off and on", func() {
				r.run()
				r.deepRecord(3 - chans)
				r.deepRecord(chans)
				r.stop()
			}},
			{"enhanced resolution on and off", func() {
				r.run()
				r.set(func(s *instrument.State) { s.EresLen = 16 })
				r.stop()
				r.run()
				r.set(func(s *instrument.State) { s.EresLen = 0 })
				r.stop()
			}},
			{"auto in bus", func() {
				r.run()
				r.post("/api/panel", `{"workspace":"bus"}`)
				r.post("/api/panel", `{"button":"auto","for":"bus"}`)
				for r.UI.AutosetBusy() {
					time.Sleep(5 * time.Millisecond)
				}
				r.post("/api/panel", `{"workspace":"scope"}`)
				r.deepRecord(chans)
				r.stop()
			}},
		}
		sample.FlatLine(4 * int(sramcapture.Words)) // made once for all: as long as the longest record of the memory, which a search of Auto may meet
		for _, s := range steps {                   // warm
			s.do()
		}
		for _, s := range steps {
			before := bigAllocs()
			s.do()
			for stack, n := range bigAllocs() {
				if n -= before[stack]; n > 0 {
					t.Errorf("%d channels, %s: %d allocations%s", chans, s.name, n, where(stack))
				}
			}
		}
	}
	if st := r.Records.Stats(); st.Made != 3 && st.Made != 2 || st.Refuse != 0 {
		t.Errorf("%+v", st)
	}
}
