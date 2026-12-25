// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"testing"
	"time"

	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// A page's tool that asks for one full-rate record at a time (the eye) has each
// in one of the long records' memories, back once the reply is sent. With every
// one held its turn waits: no picture is given out as its record, the scope goes
// on, and the record comes once a memory is free.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-001
func TestAToolsTurnTakesAMemoryAndGivesItBack(t *testing.T) {
	r := newRecordRig(t, sine)
	r.deepRecord(1)
	samples := func(f *sample.Frame) bool {
		return f.Content != sample.PeakPairs && f.Len() >= 1_000_000 && f.Store.Held()
	}
	ask := func() { r.Model.Lease("web", instrument.RecordNeed{FullRate: true, Turns: true}, 10*time.Second) }
	next := func(since uint64, most time.Duration) (*sample.Frame, func()) {
		for end := time.Now().Add(most); ; {
			ask() // renewed while it waits, as the page does: a lease that ran out on a busy host gave the scope's own picture
			f, done := r.Frames.HoldNext(func(f *sample.Frame) bool { return f.Seq != 0 && f.Seq != since && !f.Between }, min(most, time.Second))
			if f != nil || time.Now().After(end) {
				return f, done
			}
		}
	}
	ask()
	n := r.seq()
	r.after(n, "picture between the turns", func(f *sample.Frame) bool { return f.Between })
	var release []func()
	for since := uint64(0); len(release) < 3; {
		f, done := next(since, 30*time.Second)
		if f == nil {
			t.Fatal("no record for the tool")
		}
		since = f.Seq
		if !samples(f) {
			t.Fatalf("the tool's record %d is %v of %d", len(release), f.Content, f.Len())
		}
		release = append(release, done)
	}
	n = r.seq()
	if f, done := next(n, 5*time.Second); f != nil {
		done()
		t.Errorf("with every memory held the tool got %v of %d", f.Content, f.Len())
	}
	r.after(r.seq(), "picture with every memory held", func(f *sample.Frame) bool { return f.Between })
	release[0]()
	f, done := next(0, 30*time.Second)
	if f == nil || !samples(f) {
		t.Fatal("no record for the tool once a memory is free")
	}
	done()
	release[1]()
	release[2]()
	r.Model.Lease("web", instrument.RecordNeed{}, 0)
	n = r.seq()
	r.after(n, "the scope's own picture", func(f *sample.Frame) bool { return f.Content == sample.PeakPairs && !f.Between })
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		st := r.Records.Stats()
		if st.InUse == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("not every memory came back: %+v", st)
		}
	}
}
