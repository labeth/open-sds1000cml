// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"math"
	"math/rand"
	"reflect"
	"testing"

	"github.com/labeth/open-dso-core/decode"
	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// linesWords packs two lines of levels (0 or 1, a period each) into
// digital words: a on CH1, b on CH2.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func linesWords(a, b []byte) []byte {
	n := min(len(a), len(b)) / 16
	raw := make([]byte, 4*n)
	for i := range n {
		var wa, wb uint16
		for k := range 16 {
			wa |= uint16(a[16*i+k]&1) << k
			wb |= uint16(b[16*i+k]&1) << k
		}
		raw[4*i], raw[4*i+1], raw[4*i+2], raw[4*i+3] = byte(wa), byte(wa>>8), byte(wb), byte(wb>>8)
	}
	return raw
}

// burstLevels is n periods of a line that rests at idle and now and then
// carries a burst of edges a few periods apart: what a decoder makes of it
// is beside the point, only that both paths make the same.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func burstLevels(rng *rand.Rand, n int, idle byte, run int) []byte {
	out := make([]byte, 0, n)
	for len(out) < n {
		for k := rng.Intn(40 * run); k > 0 && len(out) < n; k-- {
			out = append(out, idle)
		}
		lvl := idle
		for e := rng.Intn(200); e > 0 && len(out) < n; e-- {
			lvl ^= 1
			for k := run/2 + rng.Intn(run+1); k > 0 && len(out) < n; k-- {
				out = append(out, lvl)
			}
		}
	}
	return out
}

// samplesEdges are a digital line's samples (0 or 255) as its edges.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func samplesEdges(a []uint8) decode.EdgeLine {
	var l decode.EdgeLine
	for _, v := range a {
		l.AppendLevel(v&1, 1)
	}
	return l
}

// softEdgeRun streams raw through a soft stream of proto as feedBitsQuiet
// takes it, in pieces of any size, over the edges or the samples, and
// returns its events.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func softEdgeRun(t *testing.T, proto int, p SerialParams, raw []byte, edges bool) []sramcapture.DecodedEvent {
	t.Helper()
	name, _ := softProtoName(proto)
	plan, ok := softGapFreePlan(name, p.Baud, false, softLines(proto))
	if !ok || !plan.bits {
		// a bus too fast for the plan's budget: the stream at the finest period
		plan = softPlan{log: softBitsLog(decode.StreamBitsMinPeriod), period: decode.StreamBitsMinPeriod, bits: true}
	}
	_, longest, quiet, _ := decode.StreamTiming(name, float64(p.Baud))
	d, _ := core.LookupSerialDecoder(proto)
	if !edges {
		d.Edges = nil
	}
	s := &softStream{
		p: p, proto: name, decoder: d, mask: 0xff, gapFree: true, quiet: quiet, bits: true,
		trig: StreamManual, id: sramcapture.RecordIdentity{Epoch: softEpochBase | 1},
	}
	s.setTiming(plan)
	s.newDecoder(int(quiet/s.sampleS), int((longest+quiet)/s.sampleS))
	if s.edges != edges {
		t.Fatalf("%s: edge path %v, want %v", name, s.edges, edges)
	}
	lead := int(decode.StreamLead(name, float64(p.Baud)) / s.sampleS)
	s.dec.SetLead(lead)
	s.leadWords = lead/16 + 2
	s.keepWords = int(quiet/s.sampleS)/16 + s.leadWords + 2
	e := testStreams(nil, nil)
	push := func() { e.softPush(s) }
	if !edges {
		// the samples' decoder takes the pieces the edges' does, bounded by
		// their edges: a stream decodes alike only in the same pieces
		push = func() {
			la, lb := samplesEdges(s.pendA), samplesEdges(s.pendB)
			for at, n := 0, len(s.pendA); at < n; {
				to := min(edgesEnd(&la, at, softPushEdgesMax), n)
				var b []uint8
				if len(s.pendB) == n {
					to = min(to, edgesEnd(&lb, at, softPushEdgesMax))
					b = s.pendB[at:to]
				}
				s.emit(s.dec.Push(s.pendA[at:to], b), s.ord)
				at = to
			}
			s.dropPending()
		}
	}
	rng := rand.New(rand.NewSource(int64(len(raw))))
	for at := 0; at < len(raw); {
		n := min(len(raw)-at, 4*(1+rng.Intn(3000)))
		e.feedBitsQuiet(s, raw[at:at+n])
		at += n
		if s.pending() >= 1<<16 || rng.Intn(4) == 0 {
			push()
		}
	}
	push()
	s.emit(s.dec.Flush(), s.ord)
	return s.events
}

// The digital stream decoded over its edges gives the very events the
// samples give, for every protocol with an edge decoder: one line and two,
// a threshold off the middle, line B's level set or learned; LIN's frames
// from a real line among them.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamEdgesMatchSamples(t *testing.T) {
	withBitsImage(t, func() {
		rng := rand.New(rand.NewSource(5))
		n := 0
		for proto, name := range softProtoNames {
			d, _ := core.LookupSerialDecoder(proto)
			if !decode.StreamBitsLine(name) {
				if d.Edges != nil {
					t.Errorf("%s: an edge decoder for a line the digital stream does not carry", name)
				}
				continue
			}
			if d.Edges == nil {
				t.Errorf("%s: no edge decoder", name)
				continue
			}
			n++
			for k, thr := range []float64{90, 128, 200} {
				p := SerialParams{Proto: proto, Baud: 0, Threshold: thr, HaveThr: true}
				if k == 1 {
					p.ThresholdB, p.HaveThrB = 160, true
				}
				feature, _, _, _ := decode.StreamTiming(name, 0)
				period, ok := decode.StreamBitsPlan(feature, softBitsBudget/float64(softLines(proto)))
				if !ok {
					period = decode.StreamBitsMinPeriod
				}
				run := max(2, int(feature/decode.StreamBitsPeriod(period)))
				la := burstLevels(rng, 1<<18, 1, run)
				lb := burstLevels(rng, 1<<18, byte(k&1), run)
				raw := linesWords(la, lb)
				want := softEdgeRun(t, proto, p, raw, false)
				got := softEdgeRun(t, proto, p, raw, true)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s thr %v: %d events over edges, %d over samples", name, thr, len(got), len(want))
				}
				t.Logf("%s thr %v: %d events alike", name, thr, len(want))
			}
		}
		if n < 30 {
			t.Fatalf("%d protocols with edge decoders", n)
		}
		// LIN's real frames
		const baud = 19200
		plan, _ := softGapFreePlan("lin", baud, false, 1)
		period := decode.StreamBitsPeriod(plan.period)
		var frames [][]int
		for i := range 30 {
			frames = append(frames, []int{0x80 | i, i, 0x55, 0})
		}
		raw := bitsWords(linLevels(13/period, baud, frames), 13)
		p := SerialParams{Proto: core.SerLIN, Baud: baud, Threshold: 90, HaveThr: true}
		want := softEdgeRun(t, core.SerLIN, p, raw, false)
		got := softEdgeRun(t, core.SerLIN, p, raw, true)
		if len(want) < 30 || !reflect.DeepEqual(got, want) {
			t.Fatalf("LIN: %d events over edges, %d over samples", len(got), len(want))
		}
	})
}

// ord is the float ordinal at every step and sample: a power of two from
// zero shifted, any other step or base computed.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamOrd(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	for range 200000 {
		s := &softStream{ordStep: math.Ldexp(1, rng.Intn(16)-3)}
		switch rng.Intn(4) {
		case 0:
			s.ordStep *= 1 + rng.Float64()
		case 1:
			s.ordBase = float64(rng.Int63n(1 << 40))
		}
		i := uint64(rng.Int63()) >> uint(rng.Intn(64))
		if got, want := s.ord(i), uint64(s.ordBase+float64(i)*s.ordStep); got != want {
			t.Fatalf("step %v base %v sample %d: %d, want %d", s.ordStep, s.ordBase, i, got, want)
		}
	}
}
