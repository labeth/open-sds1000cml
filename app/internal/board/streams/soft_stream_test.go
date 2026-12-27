// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"math"
	"slices"
	"testing"

	"github.com/labeth/open-dso-core/decode"
	"github.com/labeth/open-dso-core/decodedlines"
	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// linLevels is a LIN line (idle high) at baud: per frame a 13-bit break, the
// delimiter, the sync, the identifier and two data bytes with a checksum
// byte (not checked here), each frame followed by idle; levels at rate sr.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func linLevels(sr, baud float64, frames [][]int) []bool {
	var out []bool
	t := 0.0
	add := func(v bool, d float64) {
		t += d
		for float64(len(out)) < t*sr {
			out = append(out, v)
		}
	}
	char := func(v int) {
		add(false, 1/baud)
		for i := range 8 {
			add(v>>i&1 == 1, 1/baud)
		}
		add(true, 1/baud)
	}
	add(true, 20e-3)
	for _, f := range frames {
		add(false, 13/baud)
		add(true, 1/baud)
		char(0x55)
		for _, v := range f {
			char(v)
		}
		add(true, 5e-3)
	}
	add(true, 40e-3)
	return out
}

// peakWords reduces levels (m per bucket) to the stream image's peak words
// ({max2,max1,min2,min1}), the line on both channels.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func peakWords(levels []bool, m int) []byte {
	var raw []byte
	for k := 0; k+m <= len(levels); k += m {
		lo, hi := uint8(200), uint8(56)
		for _, v := range levels[k : k+m] {
			c := uint8(56)
			if v {
				c = 200
			}
			lo, hi = min(lo, c), max(hi, c)
		}
		raw = append(raw, lo, lo, hi, hi)
	}
	return raw
}

// A gap-free software stream turns the stream's peak words into frames as
// they arrive in pieces of any size, and on the stop value ends the
// transcript at the frame that holds it, with the trigger marked there.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamPeakWordsToEvents(t *testing.T) {
	const baud = 19200
	name := softProtoNames[core.SerLIN]
	log, ok := softGapFreeLog(name, baud, false)
	if !ok {
		t.Fatal("LIN is not gap-free")
	}
	feature, longest, quiet, _ := decode.StreamTiming(name, baud)
	_ = feature
	bucket := float64(uint64(1)<<log) * 2e-9
	frames := [][]int{}
	for i := range 30 {
		id := 0x10 + i%40
		bit := func(k int) int { return id >> k & 1 }
		pid := id | (bit(0)^bit(1)^bit(2)^bit(4))<<6 | (1^bit(1)^bit(3)^bit(4)^bit(5))<<7
		sum := pid
		for _, v := range []int{i, 0x80 + i} {
			if sum += v; sum > 0xff {
				sum -= 0xff
			}
		}
		frames = append(frames, []int{pid, i, 0x80 + i, ^sum & 0xff})
	}
	raw := peakWords(linLevels(8/bucket, baud, frames), 8)
	for _, stop := range []bool{false, true} {
		d, _ := core.LookupSerialDecoder(core.SerLIN)
		s := &softStream{
			p: SerialParams{Proto: core.SerLIN, Baud: baud, Threshold: 128, HaveThr: true}, proto: name, decoder: d,
			mask: 0xff, gapFree: true, quiet: quiet, log: uint8(log), trig: StreamManual, id: sramcapture.RecordIdentity{Epoch: softEpochBase | 1},
		}
		if stop {
			s.trig, s.value = StreamOnValue, 0x80+20 // frame 20's second data byte
		}
		s.sampleS = bucket / 2
		s.ordStep = float64(uint64(1) << (log - 1))
		s.dec = decode.NewStreamDecoder(s.decodeFunc(), int(quiet/s.sampleS), int((longest+quiet)/s.sampleS))
		stopped := false
		for at := 0; at < len(raw) && !stopped; {
			n := min(len(raw)-at, 4*(1+(at*7919)%3000))
			s.feedPeak(raw[at:at+n], nil)
			at += n
			frames := s.dec.Push(s.pendA, nil)
			s.pendA = s.pendA[:0]
			stopped = s.emit(frames, s.ord)
		}
		if !stopped {
			s.emit(s.dec.Flush(), s.ord)
		}
		tr := decodedlines.New(core.SerLIN+1, 1000)
		tr.Add(s.events)
		tr.Flush()
		want := len(frames)
		if stop {
			want = 1 + slices.IndexFunc(frames, func(f []int) bool { return slices.Contains(f, 0x80+20) })
		}
		if tr.Count() != want || stopped != stop {
			for i := range min(8, tr.Count()) {
				t.Log(tr.Format(i))
			}
			t.Fatalf("stop %v: %d lines (want %d), stopped %v", stop, tr.Count(), want, stopped)
		}
		for i := range tr.Count() {
			l := tr.At(i)
			if l.Note != "BRK" || l.N != 4 || l.Errs != 0 || l.Vals[1] != uint32(i) || l.Vals[2] != uint32(0x80+i) {
				t.Fatalf("line %d: %q %X", i, tr.Format(i), l.Vals[:l.N])
			}
		}
		if stop {
			last := s.events[len(s.events)-1]
			if last.Kind != sramcapture.EventTrigger || last.Sample != s.stopFirst || s.stopLast <= s.stopFirst {
				t.Fatalf("the stop: %+v first %d last %d", last, s.stopFirst, s.stopLast)
			}
		}
		for i := 1; i < len(s.events); i++ {
			if s.events[i].Sequence != s.events[i-1].Sequence+1 || s.events[i].Epoch != s.id.Epoch {
				t.Fatalf("event %d: sequence %d after %d", i, s.events[i].Sequence, s.events[i-1].Sequence)
			}
		}
	}
}

// A stop value the symbol trigger cannot match at any unit (an IR code's
// address) is matched at its place in the frame, where the transcript read it.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamValuePatternPlaces(t *testing.T) {
	for _, c := range []struct {
		proto, baud, value, unit int
		bits                     int
	}{{core.SerIRSIRC, 1667, 0x01, 1, 12}, {core.SerIRRC5, 562, 0x0C, 1, 0}, {core.SerDALI, 1200, 0x80, 1, 0}, {core.SerWiegand, 1000, 0x1234, 1, 26}} {
		s := &softStream{p: SerialParams{
			Proto: c.proto, Baud: c.baud, Bits: c.bits, ChA: 0, ChB: 1, Threshold: 128, HaveThr: true,
			ThresholdB: 128, HaveThrB: true,
		}, value: c.value, mask: core.UnitMask(SerialParams{Proto: c.proto})}
		if !s.symbolPlans(s.valuePattern(-1)) && !s.symbolPlans(s.valuePattern(c.unit)) {
			t.Errorf("protocol %d: %X matches neither at any unit nor as unit %d", c.proto, c.value, c.unit)
		}
	}
}

// A record the symbol trigger did not fire on keeps every frame, though its
// decode read the stop value: the stream goes on, and says it read it.
// TRLC-LINKS: REQ-SDS-260
func TestSoftStreamEmitReadsOnWhereTheFPGADidNotFire(t *testing.T) {
	frame := func(i0 uint64, v int) decode.StreamFrame {
		return decode.StreamFrame{I0: i0, I1: i0 + 10, Spans: []decode.StreamSpan{{Kind: "data", Val: v, I0: i0, I1: i0 + 10}}}
	}
	frames := []decode.StreamFrame{frame(0, 1), frame(20, 6), frame(40, 2)}
	s := &softStream{trig: StreamOnValue, value: 6, mask: 0xff}
	s.noStop = true
	if s.emit(frames, func(x uint64) uint64 { return x }) || !s.valueRead {
		t.Fatalf("no stop: stopped or did not read the value")
	}
	ends := 0
	for _, ev := range s.events {
		if ev.Kind == sramcapture.EventEnd {
			ends++
		}
		if ev.Kind == sramcapture.EventTrigger {
			t.Fatalf("a trigger mark where the FPGA did not fire")
		}
	}
	if ends != 3 {
		t.Fatalf("%d frames kept, want 3", ends)
	}
	s.noStop = false
	if !s.emit(frames, func(x uint64) uint64 { return x }) || s.stopUnit != 0 {
		t.Fatalf("the FPGA fired: no stop")
	}
}

// An IR code's command stops a stream where it came, the second unit of
// its frame: the symbol trigger reads a lone value as the address.
// TRLC-LINKS: REQ-SDS-260
func TestSoftStreamStopPatternAtItsPlace(t *testing.T) {
	s := &softStream{
		p:     SerialParams{Proto: core.SerIRMP, Baud: 1818, Bits: decode.IRSamsung32, Threshold: 128, HaveThr: true},
		proto: "irmp", value: 0xFD02, mask: 0xffff, stopUnit: 1,
	}
	pat := s.stopPattern()
	if len(pat) != 3 || pat[0].Kind != core.PatternStart || pat[1].Mask != 0 || pat[2].Value != 0xFD02 || pat[2].Mask != 0xffff {
		t.Fatalf("Samsung32 command FD02: %+v", pat)
	}
	s.value, s.stopUnit = 0x0707, 0 // the address: unit 0
	if pat := s.stopPattern(); len(pat) != 2 || pat[1].Value != 0x0707 {
		t.Fatalf("Samsung32 address 0707: %+v", pat)
	}
	u := &softStream{
		p: SerialParams{Proto: core.SerLIN, Baud: 19200, Threshold: 128, HaveThr: true}, proto: "lin", value: 0x55,
		mask: 0xff, stopUnit: 3,
	}
	if pat := u.stopPattern(); len(pat) != 1 { // LIN: the value at any unit
		t.Fatalf("LIN 55: %+v", pat)
	}
}

// Which buses stream gap-free from the continuous stream and which as
// captures, at their usual rates (the bench sources' and the panel's).
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamModes(t *testing.T) {
	for proto, want := range map[int]string{
		core.SerLIN: "gap-free", core.SerDMX: "gap-free", core.SerModbus: "gap-free",
		core.SerOneWire: "gap-free", core.SerDHT: "gap-free", core.SerCEC: "gap-free", core.SerJ1850: "gap-free", core.SerIRNEC: "gap-free",
		core.SerIRSIRC: "gap-free", core.SerIRRC5: "gap-free", core.SerIRRC6: "gap-free", core.SerDALI: "gap-free", core.SerPS2: "gap-free",
		core.SerWiegand: "gap-free", core.SerUSBPD: "captures", core.SerSPDIF: "captures", core.SerSWD: "captures", core.SerMDIO: "captures",
		core.SerWS281x: "captures", core.SerUART: "", core.SerMIDI: "", core.SerUSB: "",
		core.SerQuad: "gap-free", core.SerStepper: "gap-free", core.SerPWM: "captures", core.SerRCEncode: "gap-free", core.SerOOK: "gap-free",
		core.SerMiller: "captures", core.SerMorse: "gap-free", core.SerDCF77: "gap-free", core.SerEM4100: "gap-free", core.SerEM4305: "gap-free",
		core.SerT55xx: "gap-free", core.SerSWIM: "captures", core.SerSDQ: "captures", core.SerPJDL: "gap-free", core.SerDSI: "gap-free", core.SerQi: "gap-free",
		core.SerSDCard: "captures", core.SerPDI: "captures", core.SerCJTAG: "captures", core.SerMaple: "captures", core.SerCaliper: "gap-free", core.SerIRMP: "gap-free",
	} {
		baud := map[int]int{
			core.SerLIN: 19200, core.SerDMX: 250000, core.SerModbus: 19200, core.SerOneWire: 16300, core.SerDHT: 20000,
			core.SerCEC: 417, core.SerJ1850: 10400, core.SerIRNEC: 889, core.SerIRSIRC: 1667, core.SerIRRC5: 562, core.SerIRRC6: 1126, core.SerDALI: 1200,
			core.SerPS2: 16700, core.SerWiegand: 1000, core.SerUSBPD: 300000, core.SerSPDIF: 3072000, core.SerSWD: 1000000, core.SerMDIO: 1000000,
			core.SerWS281x: 800000, core.SerQuad: 10000, core.SerStepper: 5000, core.SerPWM: 10000, core.SerRCEncode: 2857, core.SerOOK: 1024, core.SerMiller: 106007,
			core.SerMorse: 500, core.SerDCF77: 333, core.SerEM4100: 1953, core.SerEM4305: 125000, core.SerT55xx: 125000, core.SerSWIM: 363636, core.SerSDQ: 98425,
			core.SerPJDL: 22727, core.SerDSI: 600, core.SerQi: 2000, core.SerSDCard: 250000, core.SerPDI: 250000, core.SerCJTAG: 250000, core.SerMaple: 1333333,
			core.SerCaliper: 12500, core.SerIRMP: 1786,
		}[proto]
		if got := SoftStreamMode(proto, baud, false); got != want {
			t.Errorf("protocol %d at %d: %q, want %q", proto, baud, got, want)
		}
	}
	// Modbus streams gap-free to 230,400 Bd (4.3 us bits at 2^9), finer
	// decimations only for the features 2^11 does not resolve.
	for _, c := range []struct {
		baud int
		mode string
		log  int
	}{{19200, "gap-free", 12}, {57600, "gap-free", 11}, {115200, "gap-free", 10}, {230400, "gap-free", 9}, {460800, "captures", 0}} {
		log, _ := softGapFreeLog("modbus", c.baud, false)
		if got := SoftStreamMode(core.SerModbus, c.baud, false); got != c.mode || log != c.log {
			t.Errorf("Modbus at %d Bd: %q at 2^%d, want %q at 2^%d", c.baud, got, log, c.mode, c.log)
		}
	}
	if log, _ := softGapFreeLog("dmx512", 250000, false); log != 9 {
		t.Errorf("DMX512 at 2^%d, want 2^9", log)
	}
	if got := SoftStreamMode(core.SerOneWire, 160000, true); got != "captures" {
		t.Errorf("1-Wire overdrive: %q", got)
	}
	// The captures' record rates: eight samples in the shortest feature.
	for _, c := range []struct {
		feature float64
		log     uint8
	}{{163e-9, 0}, {500e-9, 4}, {1.67e-6, 6}, {0.42e-6, 4}} {
		if got := softCaptureLog(c.feature); got != c.log || (got != 0 && float64(uint64(1)<<got)*2e-9*8 > c.feature) {
			t.Errorf("feature %g: log %d, want %d", c.feature, got, c.log)
		}
	}
	if math.Abs(float64(softEpochBase&0x3fffffff)) != 0 {
		t.Fatal("software stream epochs overlap the fabric's")
	}
}

// TestSoftEventsQueue queues a software stream's events past the bound the
// FPGA's decoded events have, reading them as a client does in batches
// between the adds: every event read once, in order, the queue held to
// the bound (the transcript ends incomplete, not the memory).
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftEventsQueue(t *testing.T) {
	s := &softStream{id: sramcapture.RecordIdentity{Epoch: softEpochBase | 1, Record: 1}}
	e := testStreams(nil, func(d *DecodedStreams) {
		d.soft = s
	})
	dst := make([]sramcapture.DecodedEvent, 4096)
	next := uint32(0)
	read := func() int {
		n, err := e.softRead(s.id, dst)
		if err != nil && n > 0 {
			t.Fatal(err)
		}
		for _, ev := range dst[:n] {
			if ev.Sequence != next {
				t.Fatalf("read sequence %d, want %d", ev.Sequence, next)
			}
			next++
		}
		return n
	}
	for i := range 50000 {
		s.addEvent(sramcapture.DecodedEvent{Kind: sramcapture.EventData, Value: uint32(i)})
		if i%3000 == 0 {
			read()
		}
	}
	for read() > 0 {
		continue // read drains the ring until it returns 0
	}
	if next != 50000 || s.err != nil {
		t.Fatalf("read %d of 50000 (err %v)", next, s.err)
	}
	for range 2 * softEventsMax {
		s.addEvent(sramcapture.DecodedEvent{Kind: sramcapture.EventData})
	}
	if q := len(s.events) - s.evHead; q != softEventsMax || s.err == nil || cap(s.events) > 2*softEventsMax {
		t.Fatalf("queued %d (bound %d, cap %d), err %v", q, softEventsMax, cap(s.events), s.err)
	}
}

// Only a record the symbol trigger fired on holds the stop value: one that was forced
// does not, whatever the match counter took meanwhile (the trigger set before, or a
// match after the record's end).
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestAForcedRecordIsNoHit(t *testing.T) {
	for _, c := range []struct {
		forced        bool
		before, after int
		want          bool
	}{{false, 3, 4, true}, {true, 3, 4, false}, {false, 3, 3, false}, {false, -1, 4, false}} {
		s := &softStream{trig: StreamOnValue, forced: c.forced, symCount: c.before}
		if got := s.valueHit(c.after); got != c.want {
			t.Errorf("forced %v, matches %d to %d: %v", c.forced, c.before, c.after, got)
		}
	}
}
