// ENGMODEL-OWNER-UNIT: FU-APP-BUS

package bus

import (
	"testing"
	"time"

	"github.com/labeth/open-dso-core/decodedlines"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// The pump looks at the 2^9 stream about as rarely as before (a bank fills
// in 2.1 ms) and at the 2^8 stream about every millisecond, never faster
// than streamPumpFastest nor slower than streamPumpEvery.
// TRLC-LINKS: REQ-SDS-035
func TestPumpEveryFollowsTheRate(t *testing.T) {
	for _, c := range []struct {
		rate     float64
		bank     int
		min, max time.Duration
	}{
		{0, 2048, streamPumpEvery, streamPumpEvery},
		{976562.5, 2048, 1800 * time.Microsecond, streamPumpEvery},
		{1953125, 2048, 900 * time.Microsecond, 1000 * time.Microsecond},
		{61035, 2048, streamPumpEvery, streamPumpEvery},
		{20e6, 2048, streamPumpFastest, streamPumpFastest},
		{976562.5, 0, streamPumpEvery, streamPumpEvery},
	} {
		if got := pumpEvery(c.rate, c.bank); got < c.min || got > c.max {
			t.Errorf("rate %g bank %d: %v, want %v..%v", c.rate, c.bank, got, c.min, c.max)
		}
	}
}

// A spinning pump leaves the app's reader the core once the shared ring is
// over half full, and never sleeps while the ring has room.
// TRLC-LINKS: REQ-SDS-035
func TestSpinPauseGivesTheReaderTheCore(t *testing.T) {
	w := &acquisitionWorker{sShared: true, sring: make([]byte, 1<<20)}
	w.sCount = len(w.sring) / 2
	if d := w.spinPause(6 * time.Millisecond); d != 0 {
		t.Fatalf("half full: paused %v", d)
	}
	w.sCount++
	if d := w.spinPause(6 * time.Millisecond); d != 3*time.Millisecond {
		t.Fatalf("over half full after a 6 ms pump: paused %v, want 3ms", d)
	}
	if d := w.spinPause(0); d != streamPumpFastest {
		t.Fatalf("over half full after an empty look: paused %v, want %v", d, streamPumpFastest)
	}
	w.sShared = false
	if d := w.spinPause(6 * time.Millisecond); d != 0 {
		t.Fatalf("no shared ring: paused %v", d)
	}
}

// A look that finds a full host queue reads on, so a pause's backlog is gone
// in that look and not at one queue each half millisecond, up to what the
// FPGA can have held; the transcript's health tells the most a look found and
// the longest time between two.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestPumpDrainsTheBacklogOfAPause(t *testing.T) {
	f := &workerFake{}
	f.active.Store(1)
	capture, err := sramcapture.New(f)
	if err != nil {
		t.Fatal(err)
	}
	w := &acquisitionWorker{bus: f, capture: capture, active: true, epoch: 7, lines: decodedlines.New(10, 1000)}
	f.remaining.Store(1500)
	w.pump()
	if left := f.remaining.Load(); w.fault != nil || left != 0 || w.lines.Units != 1500 || w.lines.FifoHigh != 1500 {
		t.Fatalf("a backlog of 1500: %d left, %d read, high %d (%v)", left, w.lines.Units, w.lines.FifoHigh, w.fault)
	}
	time.Sleep(20 * time.Millisecond)
	f.remaining.Store(10_000)
	w.pump()
	if left := f.remaining.Load(); left != 10_000-eventFIFO {
		t.Fatalf("a queue that never empties: one look left %d of 10000, want %d", left, 10_000-eventFIFO)
	}
	if w.lines.Gap < 20*time.Millisecond {
		t.Fatalf("the longest time between looks: %v, want 20 ms or more", w.lines.Gap)
	}
}

// streamFake is a stream image whose drum holds a backlog and has no bank ready;
// looks counts the reads of the stream's status.
type streamFake struct {
	workerFake
	looks int
	fault bool
}

// TRLC-LINKS: REQ-SDS-035
func (f *streamFake) Read(plane uint8, sel uint16) (uint16, error) {
	switch sel {
	case 13:
		return 11, nil
	case 32:
		f.looks++
		if f.fault {
			return 1<<13 | 1<<8 | 1<<6, nil
		}
		return 1<<13 | 1<<8, nil
	}
	return f.workerFake.Read(plane, sel)
}

// While the drum holds a backlog every turn of the worker looks at the banks: it
// does not wait then, and turns without a look only took the core from the app.
// After a fault there is nothing to look for, and it waits again.
// TRLC-LINKS: REQ-SDS-035
func TestEveryTurnOfASpinningPumpLooks(t *testing.T) {
	f := &streamFake{}
	capture, err := sramcapture.New(f)
	if err != nil {
		t.Fatal(err)
	}
	w := &acquisitionWorker{bus: f, capture: capture, sOn: true}
	f.looks = 0
	w.streamPump()
	if f.looks != 1 || !w.spinning() {
		t.Fatalf("the first look: %d looks, spinning %v (%v)", f.looks, w.spinning(), w.sFault)
	}
	for range 5 {
		w.streamPump()
	}
	if f.looks != 6 {
		t.Errorf("5 turns without a pause looked %d times", f.looks-1)
	}
	f.fault = true
	w.sLastPump = time.Time{}
	w.streamPump()
	if w.sFault == nil || w.spinning() {
		t.Errorf("after the fault %v: spinning %v", w.sFault, w.spinning())
	}
}
