// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"errors"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/decode"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// What a stream reads after a loss keeps its time: the time lost is counted,
// the words it held are said, at the sample where they went missing.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestALossKeepsTheTime(t *testing.T) {
	for _, c := range []struct {
		name  string
		plan  softPlan
		word  uint64 // samples a word
		quiet uint64 // words left out of a line at rest before the loss
	}{
		{"peak words", softPlan{log: 11}, 2, 0},
		{"digital words", softPlan{log: 11, period: 250, bits: true}, 16, 0},
		{"digital words, a line at rest", softPlan{log: 11, period: 250, bits: true}, 16, 1 << 14},
	} {
		d, s, clk := unstartedStream(t)
		s.setTiming(c.plan)
		s.bits, s.expected, s.skipped = c.plan.bits, 9, c.quiet
		s.dec = decode.NewStreamDecoder(func(_, _ []uint8) decode.Result { return decode.Result{} }, 16, 1<<20)
		s.sessAt = clk.now
		// a hundred milliseconds of samples, the quiet ones among them
		brought := uint64(0.1/s.sampleS) / c.word * c.word
		s.dec.Skip(int(brought - c.word*c.quiet))
		clk.now = clk.now.Add(100 * time.Millisecond)
		d.softLoss(s, errors.New("stream overrun"))
		if n := len(s.events); n != 0 {
			t.Errorf("%s: %d events before the loss is known", c.name, n)
		}
		clk.now = clk.now.Add(2 * time.Second) // the image loads again
		s.noteLost(clk.now, false)
		if len(s.events) != 1 || s.events[0].Kind != sramcapture.EventLoss {
			t.Fatalf("%s: events %+v", c.name, s.events)
		}
		ev := s.events[0]
		if ev.Sample != s.ord(brought) {
			t.Errorf("%s: lost from ordinal %d, want %d", c.name, ev.Sample, s.ord(brought))
		}
		want := 2 / s.sampleS / float64(c.word)
		if got := float64(ev.Count); got < want-2 || got > want+2 {
			t.Errorf("%s: %.0f words lost, want %.0f", c.name, got, want)
		}
		at := float64(s.dec.Next()) * s.sampleS
		if at < 2.1-3*float64(c.word)*s.sampleS || at > 2.1+3*float64(c.word)*s.sampleS {
			t.Errorf("%s: the next sample is at %.6f s, want 2.1", c.name, at)
		}
		s.noteLost(clk.now, false)
		if len(s.events) != 1 {
			t.Errorf("%s: the loss was said twice", c.name)
		}
	}
}
