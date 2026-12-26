// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// handClock is a clock moved by its sleeps and by hand.
type handClock struct{ now time.Time }

// TRLC-LINKS: REQ-SDS-018
func (c *handClock) clock() Clock {
	return Clock{Now: func() time.Time { return c.now }, Sleep: func(d time.Duration) { c.now = c.now.Add(d) }}
}

// unstartedStream is a gap-free stream on a memory that starts none.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func unstartedStream(t *testing.T) (*DecodedStreams, *softStream, *handClock) {
	t.Helper()
	d, _ := reloadStreams(t, &loadRecorder{})
	c := &handClock{now: time.Unix(1000, 0)}
	h, ok := d.h.(*boardHost)
	if !ok {
		t.Fatalf("streams on a %T", d.h)
	}
	h.clk = c.clock()
	s := restingStream()
	s.setTiming(softPlan{log: 11})
	s.bits, s.phase, s.start, s.sessAt = false, softStreaming, c.now, c.now
	s.id = sramcapture.RecordIdentity{Epoch: softEpochBase | 1, Record: 1}
	d.soft = s
	return d, s, c
}

// A stream that does not start is tried a bounded number of times, then ends
// and says why: the status read as streaming for ever.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestAStreamThatDoesNotStartEnds(t *testing.T) {
	d, s, c := unstartedStream(t)
	from, steps := c.now, 0
	for ; s.phase == softStreaming && steps < 100; steps++ {
		d.softStep()
	}
	if steps != softStartsMax || c.now.Sub(from) > 5*time.Second {
		t.Fatalf("ended after %d tries in %v, want %d", steps, c.now.Sub(from), softStartsMax)
	}
	if _, err := d.softStatus(s.id); err == nil || !strings.Contains(err.Error(), "does not start") {
		t.Errorf("the status says %v", err)
	}
	if mode, _ := d.DecodedStatus(); !strings.HasPrefix(mode, "stopped: the stream does not start") {
		t.Errorf("the mode reads %q", mode)
	}
}

// A stream that faults before its first word at every start ends as well; one
// that brought words starts again however often it loses some.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestAStreamWithoutAWordEnds(t *testing.T) {
	d, s, _ := unstartedStream(t)
	fault := errors.New("stream overrun")
	for range 3 * softStartsMax {
		s.expected = 5
		d.softLoss(s, fault)
	}
	if s.phase != softStreaming || s.err != nil {
		t.Fatalf("a stream that loses words now and then ended: %v", s.err)
	}
	for i := range softStartsMax {
		if s.phase != softStreaming {
			t.Fatalf("ended after %d starts", i)
		}
		s.expected = 0
		d.softLoss(s, fault)
	}
	if s.phase != softDone || !errors.Is(s.err, fault) {
		t.Fatalf("phase %d, error %v", s.phase, s.err)
	}
}

// A stream without the memory for its ring says so in the user's words, not with
// the name of the process that refused.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestARefusedStreamNamesNoProcess(t *testing.T) {
	d, s, _ := unstartedStream(t)
	fault := errors.New("bus worker: not enough memory for the stream")
	for range softStartsMax {
		d.softStartFailed(s, fault)
	}
	if _, err := d.softStatus(s.id); err == nil || strings.Contains(err.Error(), "bus worker") || !strings.HasSuffix(err.Error(), "start: not enough memory for the stream") || !errors.Is(err, fault) {
		t.Errorf("the status says %v", err)
	}
}
