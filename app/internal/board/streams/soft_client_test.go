// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/webclient"

	"github.com/labeth/open-dso-core/decode"
	"github.com/labeth/open-dso-core/testenv"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// rleWords undoes appendWordsRLE.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func rleWords(t *testing.T, enc []byte) []uint32 {
	t.Helper()
	var out []uint32
	for i := 0; i < len(enc); {
		k := binary.LittleEndian.Uint32(enc[i:])
		i += 4
		if k&(1<<31) != 0 {
			w := binary.LittleEndian.Uint32(enc[i:])
			i += 4
			for range k &^ (1 << 31) {
				out = append(out, w)
			}
			continue
		}
		for range k {
			out = append(out, binary.LittleEndian.Uint32(enc[i:]))
			i += 4
		}
	}
	return out
}

// The ring's coding gives back every word, masked to the lines the page
// decodes, in no more than rleBound bytes, and a quiet line in a few bytes.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestAppendWordsRLE(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for it := range 300 {
		n := rng.Intn(2000)
		raw := make([]byte, 4*n)
		for i := 0; i < n; {
			// runs of quiet words, of one busy word, and of noise
			w := []uint32{0, 0xFFFFFFFF, 0xFFFF, 0xFFFF0000, rng.Uint32(), rng.Uint32() & 0xFFFF}[rng.Intn(6)]
			for k := 1 + rng.Intn(40); k > 0 && i < n; k-- {
				binary.LittleEndian.PutUint32(raw[4*i:], w)
				i++
			}
		}
		mask := []uint32{0xFFFFFFFF, 0xFFFF, 0xFFFF0000}[it%3]
		// in place (aligned) and a byte at a time (not)
		off := 4 * (it % 2)
		if it%4 == 1 {
			off = 3
		}
		enc := core.AppendWordsRLE(make([]byte, off, 8), raw, mask)[off:]
		if len(enc) > core.RLEBound(n) {
			t.Fatalf("%d words coded in %d bytes, bound %d", n, len(enc), core.RLEBound(n))
		}
		got := rleWords(t, enc)
		if len(got) != n {
			t.Fatalf("%d words back, want %d", len(got), n)
		}
		for i, w := range got {
			if want := binary.LittleEndian.Uint32(raw[4*i:]) & mask; w != want {
				t.Fatalf("word %d: %08x, want %08x", i, w, want)
			}
		}
	}
	quiet := make([]byte, 4*65536)
	if enc := core.AppendWordsRLE(nil, quiet, 0xFFFF); len(enc) != 8 {
		t.Fatalf("a quiet second coded in %d bytes", len(enc))
	}
}

// The ring hands a page its chunks in order and whole; one that fell behind
// by the ring is told how many chunks it lost and goes on from the oldest;
// a read waits for words and returns at once when they come.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestClientTapRing(t *testing.T) {
	var tp clientTap
	tp.begin(ClientStreamInfo{Session: 9, Mask: 0xFFFFFFFF, Active: true}, 160)
	rng := rand.New(rand.NewSource(1))
	index := uint64(160)
	var sent [][]uint32
	for range 400 {
		n := 1 + rng.Intn(16384)
		raw := make([]byte, 4*n)
		for i := range raw {
			raw[i] = byte(rng.Intn(256))
		}
		tp.append(raw, index, false, true)
		index += uint64(16 * n)
		w := make([]uint32, n)
		for i := range w {
			w[i] = binary.LittleEndian.Uint32(raw[4*i:])
		}
		sent = append(sent, w)
	}
	// the whole ring, a reply at a time (each at most ClientReplyMax)
	cw, release := tp.read(0, 1<<30, 0, nil)
	if cw.Dropped == 0 || len(cw.Chunks) == 0 || cw.Chunks[0].Seq != cw.Dropped {
		t.Fatalf("a page behind by the ring: dropped %d, first chunk %+v", cw.Dropped, cw.Chunks[0].Seq)
	}
	release()
	total, seq, prev := 0, cw.Chunks[0].Seq, ClientChunk{}
	for seq < tp.nextSeq {
		cw, release = tp.read(seq, 1<<30, 0, nil)
		size := 0
		for k, c := range cw.Chunks {
			size += len(c.Enc)
			if got, want := rleWords(t, c.Enc), sent[c.Seq]; !reflect.DeepEqual(got, want) {
				t.Fatalf("chunk %d (seq %d) differs", k, c.Seq)
			}
			if prev.Words > 0 && c.Index != prev.Index+uint64(16*prev.Words) {
				t.Fatalf("chunk %d index %d", k, c.Index)
			}
			prev = c
		}
		if size > ClientReplyMax && len(cw.Chunks) > 1 {
			t.Fatalf("a reply of %d bytes", size)
		}
		total += size
		seq = cw.Next
		release()
	}
	if total > core.ClientTapBytes || total < core.ClientTapBytes/2 {
		t.Fatalf("the ring holds %d bytes", total)
	}
	if seq != 400 {
		t.Fatalf("next %d", seq)
	}
	cw, release = tp.read(0, 1<<30, 0, nil)
	// while the read writes from the ring, the owner keeps out of its words:
	// it drops the newest instead, and the next chunk marks them lost
	first := append([]byte(nil), cw.Chunks[0].Enc...)
	for range 200 {
		raw := make([]byte, 4*16384)
		tp.append(raw, index, false, true)
		index += 16 * 16384
	}
	if !bytes.Equal(first, cw.Chunks[0].Enc) || tp.written == index {
		t.Fatalf("the owner wrote over a pinned read (words to %d of %d in the ring)", tp.written, index)
	}
	release()
	if len(tp.pins) != 0 {
		t.Fatalf("pins %v", tp.pins)
	}
	tp.append(make([]byte, 64), index+999, false, true)
	if c := tp.chunks[len(tp.chunks)-1]; !c.Break {
		t.Fatalf("the words after a gap are not marked")
	}
	index += 999 + 256
	seq = tp.nextSeq
	// a read with nothing new waits, and wakes for the next chunk
	go func() {
		time.Sleep(50 * time.Millisecond)
		tp.append(make([]byte, 64), index, false, true)
	}()
	t0 := time.Now()
	cw, _ = tp.read(seq, 1<<20, 2*time.Second, nil)
	if len(cw.Chunks) != 1 || time.Since(t0) > time.Second {
		t.Fatalf("waited %v for %d chunks", time.Since(t0), len(cw.Chunks))
	}
	// frames of another session are refused
	if err := tp.post(clientFramesBody(8, 0, nil)); err == nil {
		t.Fatalf("frames of another session taken")
	}
}

// clientCase is one stream decoded by the scope and by the page.
type clientCase struct {
	name  string
	proto int
	p     SerialParams
	raw   []byte
}

// clientTestStream is a gap-free digital stream of proto as the engine makes
// it, its pushes every pushN samples.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func clientTestStream(t *testing.T, proto int, p SerialParams, pushN int) *softStream {
	t.Helper()
	name, _ := softProtoName(proto)
	plan, ok := softGapFreePlan(name, p.Baud, false, softLines(proto))
	if !ok || !plan.bits {
		// a bus too fast for the plan's budget: the stream at the finest period
		plan = softPlan{log: softBitsLog(decode.StreamBitsMinPeriod), period: decode.StreamBitsMinPeriod, bits: true}
	}
	_, longest, quiet, _ := decode.StreamTiming(name, float64(p.Baud))
	d, _ := core.LookupSerialDecoder(proto)
	s := &softStream{
		p: p, proto: name, decoder: d, mask: core.UnitMask(p), gapFree: true, quiet: quiet, bits: true,
		trig: StreamManual, id: sramcapture.RecordIdentity{Epoch: softEpochBase | 7},
	}
	s.setTiming(plan)
	s.newDecoder(int(quiet/s.sampleS), int((longest+quiet)/s.sampleS))
	s.setRest(name, float64(p.Baud), quiet)
	s.pushN = pushN
	return s
}

// clientPieces are the pieces the stream arrives in (words) and whether the
// scope checks its pushes after each.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func clientPieces(n int, seed int64) (cuts []int, checks []bool) {
	rng := rand.New(rand.NewSource(seed))
	for at := 0; at < n; {
		k := min(n-at, 1+rng.Intn(3000))
		at += k
		cuts = append(cuts, at)
		checks = append(checks, rng.Intn(3) > 0)
	}
	return cuts, checks
}

// clientWordsReply is a /api/stream/words.bin reply as the web serves it.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func clientWordsReply(cw ClientWords, enc []byte) []byte {
	hj, _ := json.Marshal(struct {
		ClientStreamInfo
		Next   uint64 `json:"next"`
		Chunks int    `json:"chunks"`
	}{cw.Info, cw.Next, len(cw.Chunks)})
	for len(hj)%4 != 0 {
		hj = append(hj, ' ')
	}
	out := append([]byte("SDW1"), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(out[4:], uint32(len(hj)))
	out = append(out, hj...)
	out = core.AppendClientChunkHeads(out, cw.Chunks)
	return append(out, enc...)
}

// A page that decodes the stream (webdec.js, as the web worker runs it)
// gives the scope the very events its own decode gives: for every protocol
// on the digital stream, one line and two, thresholds off the middle, line
// B's level set or learned, the words in pieces of any size coded in the
// scope's ring, read in replies of any size, the frames posted back in the
// page's binary form and queued by the scope; LIN's real frames among them.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestClientDecodeMatchesScope(t *testing.T) {
	testenv.NeedNode(t)
	withBitsImage(t, func() {
		rng := rand.New(rand.NewSource(11))
		var cases []clientCase
		protos := make([]int, 0, len(softProtoNames))
		for proto := range softProtoNames {
			protos = append(protos, proto)
		}
		sort.Ints(protos)
		for _, proto := range protos {
			name := softProtoNames[proto]
			if !decode.StreamBitsLine(name) {
				continue
			}
			for k, thr := range []float64{90, 128, 200} {
				p := SerialParams{Proto: proto, Threshold: thr, HaveThr: true, ChA: k & 1}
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
				cases = append(cases, clientCase{fmt.Sprintf("%s-%v", name, thr), proto, p, linesWords(la, lb)})
			}
		}
		const baud = 19200
		plan, _ := softGapFreePlan("lin", baud, false, 1)
		var frames [][]int
		for i := range 30 {
			frames = append(frames, []int{0x80 | i, i, 0x55, 0})
		}
		cases = append(cases, clientCase{
			"lin-frames", core.SerLIN,
			SerialParams{Proto: core.SerLIN, Baud: baud, Threshold: 90, HaveThr: true},
			bitsWords(linLevels(13/decode.StreamBitsPeriod(plan.period), baud, frames), 13),
		})

		dir := t.TempDir()
		type nodeCase struct {
			Name    string   `json:"name"`
			Replies []string `json:"replies"`
			Out     string   `json:"out"`
		}
		var ncs []nodeCase
		want := map[string][]sramcapture.DecodedEvent{}
		streams := map[string]*softStream{}
		engines := map[string]*DecodedStreams{}
		for ci, c := range cases {
			pushN := 1 << (10 + ci%9)
			cuts, checks := clientPieces(len(c.raw)/4, int64(ci))
			// the scope decodes
			ref := clientTestStream(t, c.proto, c.p, pushN)
			ref.dec.CutStart(0) // as a session starts (softStreamStart), the page's alike
			e := testStreams(nil, nil)
			from := 0
			for k, to := range cuts {
				e.feedBitsQuiet(ref, c.raw[4*from:4*to])
				if checks[k] && ref.pending() >= ref.pushN {
					e.softPush(ref)
				}
				from = to
			}
			e.softPush(ref)
			ref.emit(ref.dec.Flush(), ref.ord)
			want[c.name] = ref.events
			// the page decodes
			s := clientTestStream(t, c.proto, c.p, pushN)
			ec := testStreams(nil, nil)
			s.client = true
			ec.ctap.begin(s.softClientInfo(), s.dec.Next())
			nc := nodeCase{Name: c.name, Out: filepath.Join(dir, fmt.Sprintf("%d.frames", ci))}
			seq := uint64(0)
			from = 0
			for k, to := range cuts {
				ec.softClientWords(s, c.raw[4*from:4*to], checks[k])
				from = to
				if k%7 == 6 || k == len(cuts)-1 {
					for {
						cw, release := ec.ctap.read(seq, 1+rng.Intn(20000), 0, nil)
						var enc []byte
						for _, c := range cw.Chunks {
							enc = append(enc, c.Enc...)
						}
						release()
						if cw.Dropped != 0 {
							t.Fatalf("%s: the ring dropped %d chunks", c.name, cw.Dropped)
						}
						if len(cw.Chunks) == 0 {
							break
						}
						f := filepath.Join(dir, fmt.Sprintf("%d-%d.bin", ci, len(nc.Replies)))
						if err := os.WriteFile(f, clientWordsReply(cw, enc), 0o644); err != nil {
							t.Fatal(err)
						}
						nc.Replies = append(nc.Replies, f)
						seq = cw.Next
					}
				}
			}
			ncs = append(ncs, nc)
			streams[c.name], engines[c.name] = s, ec
		}
		cj := filepath.Join(dir, "cases.json")
		blob, _ := json.Marshal(ncs)
		if err := os.WriteFile(cj, blob, 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.CommandContext(t.Context(), "node", filepath.Join(webclient.Dir(), "webdec_check.mjs"), "session", cj).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "WEBDEC OK") {
			t.Fatalf("webdec_check.mjs: %v\n%s", err, out)
		}
		n := 0
		for _, nc := range ncs {
			body, err := os.ReadFile(nc.Out)
			if err != nil {
				t.Fatal(err)
			}
			through := binary.LittleEndian.Uint64(body[8:])
			s, ec := streams[nc.Name], engines[nc.Name]
			// in pieces, as the page posts them, and one posted twice
			if err := ec.PostClientFrames(body); err != nil {
				t.Fatalf("%s: %v", nc.Name, err)
			}
			if err := ec.PostClientFrames(body); err != nil {
				t.Fatalf("%s: %v", nc.Name, err)
			}
			ec.softClientFrames(s)
			if through != s.dec.Next() {
				t.Errorf("%s: the page decoded through %d, the scope's stream is at %d", nc.Name, through, s.dec.Next())
			}
			if !reflect.DeepEqual(s.events, want[nc.Name]) {
				t.Errorf("%s: %d events from the page, %d from the scope", nc.Name, len(s.events), len(want[nc.Name]))
				continue
			}
			n += len(s.events)
		}
		t.Logf("%d streams, %d events alike", len(ncs), n)
		if n < 1000 {
			t.Fatalf("only %d events", n)
		}
	})
}

// A page that takes the lease takes the decode from the scope at the next
// step: the scope decodes what it queued, then only rings the words, and
// the page's frames are its transcript, a stop on the value included; a
// page that stops asking hands the decode back with a loss mark. The lease
// also lets a stream's plan run the digital stream past the scope's budget.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestClientDecodeHandover(t *testing.T) {
	withBitsImage(t, func() {
		if plan, _ := softGapFreePlanBudget("ws281x", 0, false, 1, softBitsBudget); plan.bits {
			t.Fatalf("WS281x streams digital words within the scope's budget")
		}
		if plan, ok := softGapFreePlanBudget("ws281x", 0, false, 1, core.ClientBitsBudget); !plan.bits || !ok {
			t.Fatalf("WS281x does not stream gap-free when a page decodes")
		}
		e := testStreams(t.Logf, nil)
		if e.softBudget() != softBitsBudget {
			t.Fatalf("a budget for a page that never asked")
		}
		p := SerialParams{Proto: core.SerLIN, Baud: 19200, Threshold: 90, HaveThr: true}
		s := clientTestStream(t, core.SerLIN, p, 1<<12)
		s.trig, s.value = StreamOnValue, 0x55
		quiet := make([]byte, 4*4096)
		for i := range quiet {
			quiet[i] = 0xFF
		}
		e.softIn(s, quiet)
		if e.softClientMode(s) || s.client {
			t.Fatalf("the page decodes without the lease")
		}
		e.LeaseClientDecode()
		if e.softBudget() != core.ClientBitsBudget {
			t.Fatalf("no budget for a page that holds the lease")
		}
		if e.softClientMode(s); !s.client {
			t.Fatalf("the page does not take the decode")
		}
		at := s.dec.Next()
		e.softIn(s, quiet)
		cw, release := e.ReadClientWords(0, 1<<20, 0, nil)
		release()
		if !cw.Info.Active || cw.Info.Proto != "lin" || len(cw.Chunks) != 1 || cw.Chunks[0].Index != at || cw.Chunks[0].Words != 4096 {
			t.Fatalf("the page's read: %+v", cw)
		}
		if s.dec.Next() != at+16*4096 || s.pending() != 0 {
			t.Fatalf("the scope's decoder at %d (%d queued), want %d", s.dec.Next(), s.pending(), at+16*4096)
		}
		// the page's frames: a byte, then the value
		f := []decode.StreamFrame{
			{I0: at + 10, I1: at + 20, Spans: []decode.StreamSpan{{I0: at + 10, Kind: "sof", Text: "BRK"}, {I0: at + 12, Kind: "data", Val: 0x12}}},
			{I0: at + 30, I1: at + 40, Spans: []decode.StreamSpan{{I0: at + 31, Kind: "loss"}}},
			{I0: at + 50, I1: at + 60, Spans: []decode.StreamSpan{{I0: at + 50, Kind: "sof", Text: "BRK"}, {I0: at + 52, Kind: "data", Val: 0x55}}},
		}
		if err := e.PostClientFrames(clientFramesBody(s.id.Epoch, at+16*4096, f)); err != nil {
			t.Fatal(err)
		}
		if !e.softClientMode(s) || s.phase != softRecord {
			t.Fatalf("the value in the page's frames does not stop the stream")
		}
		var kinds []uint8
		for _, ev := range s.events {
			kinds = append(kinds, ev.Kind)
		}
		want := []uint8{
			sramcapture.EventStart, sramcapture.EventData, sramcapture.EventEnd, sramcapture.EventLoss,
			sramcapture.EventStart, sramcapture.EventData, sramcapture.EventEnd, sramcapture.EventTrigger,
		}
		if !reflect.DeepEqual(kinds, want) {
			t.Fatalf("events %v, want %v", kinds, want)
		}
		if cw, _ := e.ReadClientWords(cw.Next, 1<<20, 0, nil); cw.Info.Active {
			t.Fatalf("the page still decodes a stream that stopped")
		}
		// a page that stops asking hands the decode back
		s2 := clientTestStream(t, core.SerLIN, p, 1<<12)
		s2.id.Epoch++
		e.softClientMode(s2)
		if !s2.client {
			t.Fatalf("the page does not take the next stream")
		}
		e.ctap.mu.Lock()
		e.ctap.lease = time.Now().Add(-2 * core.ClientLease)
		e.ctap.mu.Unlock()
		e.softClientMode(s2)
		if s2.client || len(s2.events) != 1 || s2.events[0].Kind != sramcapture.EventLoss {
			t.Fatalf("the scope does not take the decode back: client %v, events %+v", s2.client, s2.events)
		}
		if err := e.PostClientFrames(clientFramesBody(s2.id.Epoch, 0, nil)); err == nil {
			t.Fatalf("frames taken after the page lost the decode")
		}
		// a plan only a page keeps up with ends when the page goes away
		s3 := clientTestStream(t, core.SerLIN, p, 1<<12)
		s3.id.Epoch += 2
		s3.overBudget = true
		e.LeaseClientDecode()
		e.softClientMode(s3)
		e.ctap.mu.Lock()
		e.ctap.lease = time.Now().Add(-2 * core.ClientLease)
		e.ctap.mu.Unlock()
		if !e.softClientMode(s3) || s3.phase != softDone || s3.err == nil {
			t.Fatalf("an over-budget stream goes on without its page: phase %v err %v", s3.phase, s3.err)
		}
	})
}

// What is lost between the stream and its transcript is said there, with its
// size: the frame a page's taking over cuts in two, the words the page did not
// get, and those it had not decoded when the stream ended; a line at rest loses
// nothing.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestClientLossesAreSaid(t *testing.T) {
	withBitsImage(t, func() {
		p := SerialParams{Proto: core.SerLIN, Baud: 19200, Threshold: 90, HaveThr: true}
		quiet, busy := make([]byte, 4*4096), make([]byte, 4*64)
		for i := range quiet {
			quiet[i] = 0xFF
		}
		for i := range busy {
			busy[i] = 0xFF * uint8(i/32&1)
		}
		losses := func(s *softStream) (counts []uint32, at []uint64) {
			for _, ev := range s.events {
				if ev.Kind == sramcapture.EventLoss {
					counts, at = append(counts, ev.Count), append(at, ev.Sample)
				}
			}
			return counts, at
		}
		start := func(before ...[]byte) (*DecodedStreams, *softStream) {
			e := testStreams(t.Logf, nil)
			s := clientTestStream(t, core.SerLIN, p, 1<<20)
			for _, w := range before {
				e.softIn(s, w)
			}
			e.LeaseClientDecode()
			if e.softClientMode(s); !s.client {
				t.Fatal("the page does not take the decode")
			}
			return e, s
		}
		// taken over inside a frame, and on a line at rest
		_, s := start(quiet, busy)
		if n, at := losses(s); len(n) != 1 || n[0] < 40 || n[0] > 64 || at[0] >= s.ord(s.dec.Next()) {
			t.Errorf("taken over inside a frame: lost %v at %v", n, at)
		}
		_, s = start(quiet, busy, quiet)
		if n, _ := losses(s); len(n) != 0 {
			t.Errorf("taken over at rest: lost %v", n)
		}
		// a stream that lost words: the page meets the gap and says it
		e, s := start(quiet)
		at := s.dec.Next()
		e.softIn(s, busy)
		s.lossDue, s.sessAt, s.sessBase = true, time.Now().Add(-time.Second), at
		s.noteLost(time.Now(), true)
		if n, _ := losses(s); len(n) != 0 {
			t.Errorf("the scope says the loss beside the page: %v", n)
		}
		next := s.dec.Next()
		e.softIn(s, busy)
		cw, release := e.ReadClientWords(0, 1<<20, 0, nil)
		release()
		if len(cw.Chunks) != 2 || cw.Chunks[1].Index != next || next <= at+16*64 || cw.Decoded != at {
			t.Fatalf("the page's words after a loss: %+v", cw)
		}
		gap := (next - at) / 16
		// it ends with nothing of that decoded
		e.softClientEnd(s, "ended")
		if n, from := losses(s); len(n) != 1 || uint64(n[0]) != gap+64 || from[0] != s.ord(at) {
			t.Errorf("ended with %d words unread: lost %v at %v, want at %d", gap+64, n, from, s.ord(at))
		}
		// the page's own loss keeps its size
		e, s = start(quiet)
		at = s.dec.Next()
		e.softIn(s, busy)
		f := []decode.StreamFrame{{I0: at + 31, I1: at + 40, Spans: []decode.StreamSpan{{I0: at + 31, Kind: "loss", Val: 7}}}}
		if err := e.PostClientFrames(clientFramesBody(s.id.Epoch, at+16*64, f)); err != nil {
			t.Fatal(err)
		}
		e.softIn(s, quiet)
		e.softClientEnd(s, "ended")
		if n, from := losses(s); !reflect.DeepEqual(n, []uint32{7}) || from[0] != s.ord(at+31) {
			t.Errorf("the page lost 7 words, the line then at rest: %v at %v", n, from)
		}
		// the page goes away: what it had not decoded is lost where it lay
		e, s = start(quiet)
		at = s.dec.Next()
		e.softIn(s, busy)
		e.ctap.mu.Lock()
		e.ctap.lease = time.Now().Add(-2 * core.ClientLease)
		e.ctap.mu.Unlock()
		if e.softClientMode(s); s.client {
			t.Fatal("the scope does not take the decode back")
		}
		if n, from := losses(s); !reflect.DeepEqual(n, []uint32{64}) || from[0] != s.ord(at) {
			t.Errorf("handed back with 64 words undecoded: lost %v at %v, want at %d", n, from, s.ord(at))
		}
	})
}

// clientBenchWords is a worker packet (64 KB) of busy two-line words, or of
// a quiet line.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func clientBenchWords(quiet bool) []byte {
	raw := make([]byte, softReadBytes)
	rng := rand.New(rand.NewSource(1))
	for i := range raw {
		raw[i] = byte(rng.Intn(256))
		if quiet {
			raw[i] = 0xFF
		}
	}
	return raw
}

// BenchmarkClientTapAppend is the scope's cost of handing a page the words
// (the owner's softClientWords: code into the ring), per worker packet of
// 16384 words; ns/op / 16384 is a word's.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func BenchmarkClientTapAppend(b *testing.B) {
	for _, quiet := range []bool{false, true} {
		b.Run(map[bool]string{false: "busy", true: "quiet"}[quiet], func(b *testing.B) {
			raw := clientBenchWords(quiet)
			var tp clientTap
			tp.begin(ClientStreamInfo{Session: 1, Mask: 0xFFFFFFFF, Active: true}, 0)
			b.SetBytes(int64(len(raw)))
			idx := uint64(0)
			for b.Loop() {
				tp.append(raw, idx, false, true)
				idx += uint64(4 * len(raw))
			}
		})
	}
}

// BenchmarkClientTapRead is the cost of a page's read: the chunks of a
// two-megabyte reply found and pinned in the ring, and released (the reply
// is written from the ring).
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func BenchmarkClientTapRead(b *testing.B) {
	raw := clientBenchWords(false)
	var tp clientTap
	tp.begin(ClientStreamInfo{Session: 1, Mask: 0xFFFFFFFF, Active: true}, 0)
	for k := range 48 {
		tp.append(raw, uint64(k*len(raw)*4), false, true)
	}
	dst := make([]ClientChunk, 0, 64)
	b.ReportAllocs()
	for b.Loop() {
		cw, release := tp.read(tp.chunks[0].Seq, 2<<20, 0, dst)
		if len(cw.Chunks) == 0 {
			b.Fatal("no chunks")
		}
		release()
	}
}

// BenchmarkClientFrames is the scope's cost of a page's frames: a post of
// 1000 Maple-like frames (a start, eight data bytes) read into the queue,
// taken by the owner and emitted as the transcript's events; ns/op / 1000
// is a frame's.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func BenchmarkClientFrames(b *testing.B) {
	var frames []decode.StreamFrame
	for i := range 1000 {
		at := uint64(1000 * (i + 1))
		f := decode.StreamFrame{I0: at, I1: at + 900, Spans: []decode.StreamSpan{{I0: at, Kind: "sof", Text: "SOF"}}}
		for k := range 8 {
			f.Spans = append(f.Spans, decode.StreamSpan{I0: at + 100*uint64(k), Kind: "data", Val: k})
		}
		frames = append(frames, f)
	}
	e := testStreams(nil, nil)
	s := &softStream{mask: 0xff, ordStep: 1, id: sramcapture.RecordIdentity{Epoch: 5}}
	e.ctap.begin(ClientStreamInfo{Session: 5, Active: true}, 0)
	body := clientFramesBody(5, 1<<30, frames)
	b.ReportAllocs()
	for b.Loop() {
		// a fresh page each time (posted frames are taken once)
		e.ctap.mu.Lock()
		e.ctap.havePosted = false
		e.ctap.mu.Unlock()
		if err := e.PostClientFrames(body); err != nil {
			b.Fatal(err)
		}
		e.softClientFrames(s)
		s.events, s.evHead = s.events[:0], 0
	}
}

// BenchmarkSoftFeedEdges is, for comparison, the scope's own cost of the
// same packet decoded (SWD, the densest edge bus): feedBitsQuiet and the
// decode, per packet of busy words.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func BenchmarkSoftFeedEdges(b *testing.B) {
	withBitsImage(&testing.T{}, func() {
		raw := clientBenchWords(false)
		p := SerialParams{Proto: core.SerSWD, Threshold: 128, HaveThr: true}
		t := &testing.T{}
		s := clientTestStream(t, core.SerSWD, p, 1<<18)
		e := testStreams(nil, nil)
		b.SetBytes(int64(len(raw)))
		for b.Loop() {
			e.feedBitsQuiet(s, raw)
			if s.pending() >= s.pushN {
				e.softPush(s)
			}
			s.events, s.evHead = s.events[:0], 0
		}
	})
}

// clientFramesBody is frames as a page posts them (webdec.js
// webdecFramesBody): every span, the first one's text when it opens the
// frame, a "loss" span as a frame's only one.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func clientFramesBody(session uint32, through uint64, frames []decode.StreamFrame) []byte {
	b := append([]byte(nil), "SDF1"...)
	b = binary.LittleEndian.AppendUint32(b, session)
	b = binary.LittleEndian.AppendUint64(b, through)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(frames)))
	kinds := map[string]byte{"data": 0, "frame-error": 1, "parity-error": 2, "gap": 3, "sof": 4, "loss": 6}
	for _, f := range frames {
		b = binary.LittleEndian.AppendUint64(b, f.I0)
		b = binary.LittleEndian.AppendUint64(b, f.I1)
		text := ""
		if len(f.Spans) > 0 && f.Spans[0].Kind == "sof" {
			text = f.Spans[0].Text
		}
		b = binary.LittleEndian.AppendUint16(b, uint16(len(f.Spans)))
		b = append(b, byte(len(text)), 0)
		b = append(b, text...)
		for _, sp := range f.Spans {
			k, ok := kinds[sp.Kind]
			if !ok {
				k = 5
			}
			b = binary.LittleEndian.AppendUint64(b, sp.I0)
			b = binary.LittleEndian.AppendUint32(b, uint32(int32(sp.Val)))
			b = append(b, k)
		}
	}
	return b
}

// A page's posts are bounded in their spans too, not only in their frames: a few
// posts of many spans held 100 MB while the owner was busy. A queue that grew gives
// its memory back at the session's end.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestClientFramesAreBoundedInTheirSpans(t *testing.T) {
	var tp clientTap
	tp.begin(ClientStreamInfo{Session: 9, Mask: 0xFFFFFFFF, Active: true}, 0)
	big := func(at uint64) []byte {
		f := make([]decode.StreamFrame, 4)
		for i := range f {
			f[i] = decode.StreamFrame{I0: at + uint64(i), I1: at + uint64(i), Spans: make([]decode.StreamSpan, 65535)}
			for k := range f[i].Spans {
				f[i].Spans[k].Kind = "data"
			}
		}
		return clientFramesBody(9, at, f)
	}
	if err := tp.post(big(1)); err != nil {
		t.Fatal(err)
	}
	if err := tp.post(big(10)); !errors.Is(err, core.ErrClientQueueFull) || len(tp.spans) != 4*65535 || len(tp.frames) != 4 {
		t.Fatalf("the second: %v, %d spans in %d frames held", err, len(tp.spans), len(tp.frames))
	}
	tp.end("the stream stopped")
	if cap(tp.spans) > 1<<16 {
		t.Errorf("room for %d spans kept", cap(tp.spans))
	}
}

// A count of frames past a 32-bit int is refused, and changes nothing.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestClientFramesCountIsUnsigned(t *testing.T) {
	var tp clientTap
	tp.begin(ClientStreamInfo{Session: 9, Mask: 0xFFFFFFFF, Active: true}, 100)
	b := clientFramesBody(9, 1<<40, nil)
	binary.LittleEndian.PutUint32(b[16:], 0xffffffff)
	if err := tp.post(b); !errors.Is(err, core.ErrNotFrames) || tp.decoded != 100 {
		t.Errorf("%v, decoded through %d", err, tp.decoded)
	}
}

// A new session keeps out of the words a page is still being sent of the last one,
// and is not held up by it.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestANewSessionSparesTheWordsBeingSent(t *testing.T) {
	var tp clientTap
	info := ClientStreamInfo{Session: 9, Mask: 0xFFFFFFFF, Active: true}
	words := func(v byte) []byte { return bytes.Repeat([]byte{v, v + 1, v + 2, v + 3, 7, 6, 5, v}, 8192) }
	tp.begin(info, 0)
	for i := range 40 {
		tp.append(words(1), uint64(16*16384*i), false, true)
	}
	cw, release := tp.read(0, 1<<30, 0, nil)
	var sent [][]byte
	for _, c := range cw.Chunks {
		sent = append(sent, append([]byte(nil), c.Enc...))
	}
	tp.end("started again")
	info.Session++
	tp.begin(info, 0)
	from := tp.nextSeq
	tp.append(words(100), 0, false, true)
	if now, done := tp.read(from, 1<<30, 0, nil); len(now.Chunks) != 1 {
		t.Error("the new session's first words were dropped")
	} else {
		done()
	}
	for i := range 400 { // several times round the ring
		tp.append(words(100), uint64(16*16384*(1+i)), false, true)
	}
	for i, c := range cw.Chunks {
		if !bytes.Equal(c.Enc, sent[i]) {
			t.Fatalf("chunk %d of %d was overwritten while it was sent", i, len(cw.Chunks))
		}
	}
	release()
	dropped := tp.dropped
	tp.append(words(100), 16*16384*500, false, true)
	if tp.dropped != dropped {
		t.Error("no word is taken after the reply was sent")
	}
}

// Each time a page takes the decode it is a new session: frames it decoded before the
// scope had it back are refused, and the page starts afresh.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestEachHandoverIsASession(t *testing.T) {
	var tp clientTap
	info := ClientStreamInfo{Session: 9, Mask: 0xFFFFFFFF, Active: true}
	seen := map[uint32]bool{}
	for i := range 6 {
		if i == 4 {
			info.Session++ // the next stream
		}
		tp.begin(info, 0)
		cw, release := tp.read(0, 1<<20, 0, nil)
		release()
		if seen[cw.Info.Session] {
			t.Errorf("session %d came again", cw.Info.Session)
		}
		for old := range seen {
			if err := tp.post(clientFramesBody(old, 0, nil)); err == nil {
				t.Errorf("frames of session %d taken in %d", old, cw.Info.Session)
			}
		}
		if err := tp.post(clientFramesBody(cw.Info.Session, 0, nil)); err != nil {
			t.Error(err)
		}
		seen[cw.Info.Session] = true
		tp.end("the page stopped asking")
	}
}
