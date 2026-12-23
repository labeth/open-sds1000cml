// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"testing"

	"github.com/labeth/open-dso-core/decode"
	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
)

// beatHost counts the owner's heartbeats.
type beatHost struct {
	hal.SessionHost
	beats int
}

// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func (h *beatHost) Beat() { h.beats++ }

// pwmStream is a PWM stream planned for baud, and raw 2^18 samples of a
// square of freq as it reads them.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func pwmStream(t *testing.T, baud int, freq float64) (*softStream, []byte) {
	t.Helper()
	plan, ok := softGapFreePlan("pwm", baud, false, 1)
	if !ok || !plan.bits {
		t.Fatalf("PWM at %d Hz: no digital stream", baud)
	}
	_, longest, quiet, _ := decode.StreamTiming("pwm", float64(baud))
	dec, _ := core.LookupSerialDecoder(core.SerPWM)
	s := &softStream{
		p:     SerialParams{Proto: core.SerPWM, Baud: baud, Threshold: 128, HaveThr: true},
		proto: "pwm", decoder: dec, mask: 0xff, gapFree: true, bits: true, quiet: quiet, phase: softStreaming, trig: StreamManual,
	}
	s.setTiming(plan)
	s.newDecoder(int(quiet/s.sampleS), int((longest+quiet)/s.sampleS))
	lead := int(decode.StreamLead("pwm", float64(baud)) / s.sampleS)
	s.setLead(lead)
	s.leadWords = lead/16 + 2
	s.keepWords = int(quiet/s.sampleS)/16 + s.leadWords + 2
	levels := make([]byte, 1<<18)
	for i := range levels {
		levels[i] = byte(int(float64(i)*s.sampleS*freq*2) & 1)
	}
	return s, linesWords(levels, levels)
}

// A line 200 times faster than the stream was planned for is decoded in
// bounded pieces, the heartbeat beating between them, and once its
// transcript overflowed nothing more is decoded: one step decoded all of it
// and held the device past the supervisor's three seconds.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamOverloadStaysBounded(t *testing.T) {
	withBitsImage(t, func() {
		s, raw := pwmStream(t, 1000, 200e3)
		most := 0
		edges := s.decoder.Edges
		s.decoder.Edges = func(a, b *decode.EdgeLine, sampleS float64, p SerialParams) decode.Result {
			most = max(most, len(a.At))
			return edges(a, b, sampleS, p)
		}
		h := &beatHost{}
		d := testStreams(nil, nil)
		d.Attach(h)
		d.softFeed(s, raw)
		if len(s.pendEA.At) < 4*softPushEdgesMax {
			t.Fatalf("%d edges queued: no overload", len(s.pendEA.At))
		}
		d.softPush(s)
		if most > 2*softPushEdgesMax {
			t.Errorf("a decode of %d edges, want at most %d and the open window's", most, softPushEdgesMax)
		}
		if h.beats < 2 {
			t.Errorf("%d heartbeats in the step", h.beats)
		}
		if s.err == nil {
			t.Fatal("the overflowed transcript has no reason")
		}
		if s.pending() != 0 {
			t.Errorf("%d samples still queued", s.pending())
		}
		most = 0
		d.softFeed(s, raw)
		d.softPush(s)
		if most != 0 || s.pending() != 0 {
			t.Errorf("decoded %d edges after the transcript ended, %d samples queued", most, s.pending())
		}
	})
}

// Every digital stream's line is decoded in pieces of at most
// softPushEdgesMax edges, whatever the bus: a line an edge in three samples,
// which no bus the stream was planned for has, and one in seven, which a fast
// one can. A Miller line of either packed as much into one decode as the PWM
// line that stopped the device.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamDenseLinesInPieces(t *testing.T) {
	withBitsImage(t, func() {
		tried := 0
		for proto, name := range softProtoNames {
			plan, ok := softGapFreePlan(name, 0, false, softLines(proto))
			if !ok || !plan.bits {
				continue
			}
			tried++
			for _, run := range []int{3, 7} {
				s := clientTestStream(t, proto, SerialParams{Proto: proto, Threshold: 128, HaveThr: true}, 1<<18)
				levels := make([]byte, 1<<18)
				for i := range levels {
					levels[i] = byte(i / run & 1)
				}
				h := &beatHost{}
				d := testStreams(nil, nil)
				d.Attach(h)
				d.softFeed(s, linesWords(levels, levels))
				edges := len(s.pendEA.At)
				d.softPush(s)
				if s.err == nil && h.beats < edges/softPushEdgesMax {
					t.Errorf("%s, %d samples an edge: %d edges decoded in %d pieces", name, run, edges, h.beats)
				}
			}
		}
		if tried < 20 {
			t.Errorf("%d protocols tried", tried)
		}
	})
}

// A PWM line planned at its own frequency reads every period, from a
// servo's 50 Hz to the fastest the digital stream resolves.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamPWMAtItsFrequency(t *testing.T) {
	withBitsImage(t, func() {
		for _, f := range []int{50, 1000, 10000} {
			s, raw := pwmStream(t, f, float64(f))
			d := testStreams(nil, nil)
			for range 4 {
				d.softFeed(s, raw)
				d.softPush(s)
			}
			units := 0
			for _, ev := range s.events {
				if ev.Valid {
					units++
				}
			}
			// each block of samples starts its square anew: a period cut a block
			want := int(4 * float64(1<<18) * s.sampleS * float64(f))
			if units < want-12 || units > want+12 || s.err != nil {
				t.Errorf("%d Hz: %d periods, want about %d (%v)", f, units, want, s.err)
			}
		}
	})
}

// A record of the captures mode on a line far faster than the stream was set
// for is decoded in part, to a bounded number of edges, and one at its own
// rate whole.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftCaptureDecodesABoundedRecord(t *testing.T) {
	var s *softStream
	withBitsImage(t, func() { s, _ = pwmStream(t, 1000, 200e3) })
	line := func(edgeEvery int) []uint8 {
		l := make([]uint8, 1<<20) // the longest record a line has
		for i := range l {
			l[i] = uint8(40 + 160*(i/edgeEvery&1))
		}
		return l
	}
	feature, longest, _, _ := decode.StreamTiming(s.proto, 1000)
	decoded := 0
	inner := s.decoder.Decode
	s.decoder.Decode = func(a, b []uint8, sampleS float64, p SerialParams) decode.Result {
		decoded = max(decoded, len(a))
		return inner(a, b, sampleS, p)
	}
	if _, part := s.softRecordFrames(line(3), nil, feature, longest); part > 3*(softRecordEdgesMax+1) || decoded > part {
		t.Errorf("a line with an edge every 3 samples: %d samples decoded, %d said", decoded, part)
	}
	if _, part := s.softRecordFrames(line(512), nil, feature, longest); part != 1<<20 {
		t.Errorf("a line at its rate: %d samples decoded", part)
	}
}
