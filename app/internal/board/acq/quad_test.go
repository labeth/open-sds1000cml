// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"math"
	"math/rand/v2"
	"testing"

	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/prototrig"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// vdivFE is a front end at one V/div and probe on both channels.
type vdivFE struct {
	frontEnd
	vdiv, probe float64
}

func (f *vdivFE) Get(int) hal.Channel {
	return hal.Channel{On: true, VoltsDiv: f.vdiv, Probe: f.probe}
}

// quadFrame is a two-trace frame of n samples.
func quadFrame(n int) *sample.Frame {
	return &sample.Frame{Traces: []sample.Trace{{Codes8: make([]uint8, n), Valid: n}, {Ch: 1, Codes8: make([]uint8, n), Valid: n}}}
}

// edgeOn is an edge trigger on channel ch.
func edgeOn(ch int) hal.TriggerSpec {
	return hal.TriggerSpec{Stages: []hal.TrigStage{{Node: hal.NodeEdge, Source: hal.Source{Kind: hal.Analog, Index: ch}}}}
}

// busOn is a trigger on bus proto, its first line on channel ch.
func busOn(proto, ch int) hal.TriggerSpec {
	return hal.TriggerSpec{Stages: []hal.TrigStage{{
		Node: hal.NodeProtocol, Source: hal.Source{Kind: hal.Analog, Index: ch},
		Proto: &prototrig.Bus{Request: prototrig.SerialParams{Proto: proto, ChA: ch, ChB: 1 - ch}},
	}}}
}

// quadBoard is a test board at 100 mV/div whose trigger reads
// channel ch.
func quadBoard(ch int) (*Board, *fakeMem) {
	b, m, _ := newTestBoard()
	b.SetFrontEnd(&vdivFE{vdiv: .1, probe: 1})
	b.trig.reads = ch
	return b, m
}

// One channel on at the full rate, its trigger on
// it, plans the one-channel mode: half the sample interval, twice the
// samples, four a word in the capture configuration, the record marked as
// the mode's; two channels, a decimated timebase or the
// mode off plan the two-channel rate.
// TRLC-LINKS: REQ-SDS-293
func TestQuadPlan(t *testing.T) {
	b, m := quadBoard(1)
	two, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 50e-9})
	if err != nil {
		t.Fatal(err)
	}
	one, err := b.Planner().Plan(hal.Request{Channels: []int{1}, TimePerDivS: 50e-9, PretrigFrac: .5})
	if err != nil {
		t.Fatal(err)
	}
	if one.SampleS != two.SampleS/2 || one.Depth != 2*two.Depth || one.WinSamples != 2*two.WinSamples || !quadPlan(one) || quadPlan(two) {
		t.Fatalf("one channel at 50ns/div: %g s, %d samples (two channels: %g s, %d)", one.SampleS, one.Depth, two.SampleS, two.Depth)
	}
	for _, r := range []hal.Request{
		{Channels: []int{1}, TimePerDivS: 1},
	} {
		if p, err := b.Planner().Plan(r); err != nil || quadPlan(p) {
			t.Fatalf("%+v planned the one-channel mode: %+v %v", r, p, err)
		}
	}
	b.SetOneChannelMode(false)
	if p, _ := b.Planner().Plan(hal.Request{Channels: []int{1}, TimePerDivS: 50e-9}); quadPlan(p) || b.OneChannelMode() {
		t.Fatal("the mode off still plans it")
	}
	b.SetOneChannelMode(true)
	if err := b.Acquirer().Configure(one); err != nil {
		t.Fatal(err)
	}
	if b.planned.perWord != 4 || b.planned.words != uint32(one.Depth/4) || b.planned.pre != b.planned.words/2 {
		t.Fatalf("the one-channel configuration: %d a word, %d words, %d before the trigger", b.planned.perWord, b.planned.words, b.planned.pre)
	}
	if err := b.Acquirer().Arm(); err != nil {
		t.Fatal(err)
	}
	if b.armedQuadCh() != 1 || len(m.armed) == 0 {
		t.Fatalf("armed on channel %d, want 1", b.armedQuadCh())
	}
	rec := b.quadRecord(sramcapture.Metadata{SamplesPerWord: 2, SampleRateHz: 500e6, Length: 10})
	if !rec.Quad || rec.SamplesPerWord != 4 || rec.SampleRateHz != 1e9 || !recordContent(rec).Has(sample.RawFullRate) {
		t.Fatalf("the one-channel record: %+v", rec)
	}
	if w := Window(rec, sample.Main, 0, 10, 0); w.Span != 40 || w.Want != sample.RawFullRate {
		t.Fatalf("its whole window: %+v", w)
	}
}

// The mode shows only the channel the trigger reads: an edge, pulse or
// video trigger on one channel reads it, a free-running one none, and a
// gate, pattern, protocol, a second channel or another source leave the
// mode off, but for a bus of one line and a zone on that channel. A trigger programmed onto the other channel after a one-channel
// plan configures that plan again at the two-channel rate; the trigger the
// state being committed asks for decides before it is programmed.
// TRLC-LINKS: REQ-SDS-293
func TestQuadFollowsTheTrigger(t *testing.T) {
	two := hal.TriggerSpec{Stages: []hal.TrigStage{edgeOn(0).Stages[0], edgeOn(1).Stages[0]}}
	gated := edgeOn(0)
	gated.Stages[0].Gate = &hal.Gate{}
	ext := edgeOn(0)
	ext.Stages[0].Source.Kind = hal.External
	zoned := edgeOn(1)
	zoned.Stages[0].Zones = []hal.Zone{{Source: hal.Source{Kind: hal.Analog, Index: 1}}}
	zonedOff := edgeOn(0)
	zonedOff.Stages[0].Zones = zoned.Stages[0].Zones
	for _, c := range []struct {
		name string
		s    hal.TriggerSpec
		want int
	}{
		{"edge C1", edgeOn(0), 0},
		{"edge C2", edgeOn(1), 1},
		{"pulse C2", hal.TriggerSpec{Stages: []hal.TrigStage{{Node: hal.NodePulse, Source: hal.Source{Kind: hal.Analog, Index: 1}}}}, 1},
		{"UART C2", busOn(core.SerUART, 1), 1},
		{"SPI", busOn(core.SerSPI, 0), -1},
		{"zone on its channel", zoned, 1},
		{"zone on the other", zonedOff, -1},
		{"free run", hal.TriggerSpec{FreeRun: true}, quadAnyTrigger},
		{"two channels", two, -1},
		{"gated", gated, -1},
		{"external", ext, -1},
		{"pattern", hal.TriggerSpec{Stages: []hal.TrigStage{{Node: hal.NodePattern}}}, -1},
	} {
		if got := triggerReads(c.s); got != c.want {
			t.Errorf("%s: reads %d, want %d", c.name, got, c.want)
		}
	}
	b, _ := quadBoard(0)
	r := hal.Request{Channels: []int{0}, TimePerDivS: 50e-9}
	one, err := b.Planner().Plan(r)
	if err != nil || !quadPlan(one) {
		t.Fatalf("C1 shown, trigger on C1: %+v %v", one, err)
	}
	if err := b.Acquirer().Configure(one); err != nil {
		t.Fatal(err)
	}
	b.trig.reads = 1
	b.keepQuadTrigger()
	if quadPlan(b.plan) || b.planned.quad || b.plan.SampleS != 2*one.SampleS || b.planned.perWord != 2 {
		t.Fatalf("a trigger on C2 kept the one-channel plan: %+v", b.plan)
	}
	if p, _ := b.Planner().Plan(r); quadPlan(p) {
		t.Fatal("the next plan ignores the trigger on C2")
	}
	// the state being committed asks for its trigger before it is programmed
	b.trig.reads = 0
	b.SetWantedTrigger(func() hal.TriggerSpec { return edgeOn(1) })
	if p, _ := b.Planner().Plan(r); quadPlan(p) {
		t.Fatal("C1 planned the one-channel mode with the wanted trigger on C2")
	}
	if p, _ := b.Planner().Plan(hal.Request{Channels: []int{1}, TimePerDivS: 50e-9}); !quadPlan(p) {
		t.Fatal("C2 did not plan the one-channel mode with the wanted trigger on it")
	}
	// ... unless the plan names the trigger committed with it: the wanted one
	// may have moved on since
	r.Trigger = new(edgeOn(0))
	p, _ := b.Planner().Plan(r)
	if !quadPlan(p) || p.IndexStep != quadIndexStep || p.Request.Trigger != nil {
		t.Fatalf("C1 with its committed trigger on it: %+v", p)
	}
	b.SetWantedTrigger(func() hal.TriggerSpec { return edgeOn(0) })
	r.Trigger = new(edgeOn(1))
	if p, _ := b.Planner().Plan(r); quadPlan(p) || p.IndexStep != 0 {
		t.Fatal("the mode was planned for a trigger not committed yet")
	}
}

// A one-channel record's raw words fill the shown trace with four samples
// each in order and the other with quadIdle; its envelope words give each
// bucket's minimum and maximum over both paths.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-040
func TestQuadFrameWriter(t *testing.T) {
	m := sramcapture.Metadata{Quad: true, SamplesPerWord: 4}
	f := quadFrame(8)
	w := FrameWriter{F: f, M: m, Ch: 1}
	if _, err := w.Write([]byte{1, 2, 3, 4, 5, 6, 7, 8}); err != nil || w.N != 8 {
		t.Fatal(err, w.N)
	}
	for k := range 8 {
		if f.Codes8(1)[k] != uint8(k+1) || f.Codes8(0)[k] != quadIdle {
			t.Fatalf("sample %d: shown %d, idle %d", k, f.Codes8(1)[k], f.Codes8(0)[k])
		}
	}
	if _, err := w.Write([]byte{1, 2, 3, 4}); err == nil {
		t.Fatal("a payload beyond the frame was taken")
	}
	f = quadFrame(4)
	w = FrameWriter{F: f, M: m, Ch: 0, Envelope: true}
	if _, err := w.Write([]byte{10, 12, 200, 190, 30, 20, 90, 95}); err != nil || w.N != 4 {
		t.Fatal(err, w.N)
	}
	if p0, p1 := f.Codes8(0), f.Codes8(1); p0[0] != 10 || p0[1] != 200 || p0[2] != 30 || p0[3] != 90 ||
		p1[0] != 12 || p1[1] != 190 || p1[2] != 20 || p1[3] != 95 {
		t.Fatalf("envelope paths %v %v, want 10 200 30 90 and 12 190 20 95", p0, p1)
	}
}

// An envelope of the one-channel mode reads the signal's own extremes:
// each path's minima lose its lowest converter offset and maxima its
// highest, the other path is matched to the shown channel's own (gain ratio
// and offset), and the shown trace takes the lower minimum and the higher
// maximum; the idle trace reads mid-scale. On either channel.
// TRLC-LINKS: REQ-SDS-293, REQ-SDS-016
func TestQuadEnvelopeMerge(t *testing.T) {
	const top, base = 200.0, 48.0
	for _, ch := range []int{0, 1} {
		b, _ := quadBoard(ch)
		cal := &InterleaveCalibration{Vdiv: [2]float64{2, 2}, Offset: [2][5]float64{{3, -6, -7, 5, 5}, {-2, -1, 0, 1, 2}}}
		b.SetInterleaveCalibration(cal)
		b.cond.quad = quadEstimator{ratio: 1.25, ratioKnown: true, ready: true}
		// a path's reading of level x: its own channel's path reads x, the
		// other path 128 + (x-128) times the ratio (CH2 path over CH1
		// path) plus the offset
		read := func(path int, x float64) float64 {
			if path == ch {
				return x
			}
			if ch == 0 {
				return 128 + (x-128)*1.25
			}
			return 128 + (x-128)/1.25
		}
		var payload []byte
		for range 4 {
			lo := [2]float64{read(0, base) - 7, read(1, base) - 2}
			hi := [2]float64{read(0, top) + 5, read(1, top) + 2}
			payload = append(payload, uint8(math.Round(lo[0])), uint8(math.Round(lo[1])), uint8(math.Round(hi[0])), uint8(math.Round(hi[1])))
		}
		f := quadFrame(8)
		w := FrameWriter{F: f, M: sramcapture.Metadata{Quad: true, SamplesPerWord: 4}, Ch: ch, Envelope: true}
		if _, err := w.Write(payload); err != nil {
			t.Fatal(err)
		}
		b.mergeQuadEnvelope(ch, f)
		q := f.Precision(ch)
		for k := 0; k < 8; k += 2 {
			lo, hi := min(q[k], q[k+1]), max(q[k], q[k+1])
			if math.Abs(float64(lo)/256-base) > 0.7 || math.Abs(float64(hi)/256-top) > 0.7 {
				t.Fatalf("C%d pair %d: %.2f..%.2f, want %g..%g", ch+1, k/2, float64(lo)/256, float64(hi)/256, base, top)
			}
			// the codes within one of the levels: the test's own payload is
			// rounded to whole codes before the 1.25 gain
			if c := f.Codes8(ch); math.Abs(float64(min(c[k], c[k+1]))-base) > 1 || math.Abs(float64(max(c[k], c[k+1]))-top) > 1 {
				t.Fatalf("C%d pair %d codes %d %d", ch+1, k/2, c[k], c[k+1])
			}
			if f.Codes8(1 - ch)[k] != quadIdle {
				t.Fatalf("C%d: idle trace %d", ch+1, f.Codes8(1 - ch)[k])
			}
		}
	}
}

// quadSignal is n merged codes of a sine (amplitude a codes, f cycles a
// nanosecond, from phase) as the two paths sample it with channel ch shown, and the
// sine on the shown path's own grid: the CH1 converters at the even
// nanoseconds, the CH2 converters quadSkewNs after them at ratio of their
// gain and delta codes above their offset; noise of sd codes.
func quadSignal(ch, n int, a, f, phase, ratio, delta, sd float64, rng *rand.Rand) (codes []uint8, truth []float64) {
	codes, truth = make([]uint8, n), make([]float64, n)
	gain, off := [2]float64{1, ratio}, [2]float64{0, delta} // a path's, against the CH1 path's
	ref := 0.                                               // the shown path's first sample time
	if ch == 1 {
		gain, off, ref = [2]float64{1 / ratio, 1}, [2]float64{-delta, 0}, quadSkewNs-1
	}
	for k := range n {
		p, at := k&1, float64(k)
		if p == 1 {
			at = float64(k-1) + quadSkewNs
		}
		truth[k] = 128 + a*math.Sin(2*math.Pi*f*(float64(k)+ref)+phase)
		v := 128 + gain[p]*a*math.Sin(2*math.Pi*f*at+phase) + off[p] + rng.NormFloat64()*sd
		codes[k] = uint8(max(0, min(255, math.Round(v))))
	}
	return codes, truth
}

// The merge brings the other path to the shown channel's: a 325 MHz tone
// sampled with the CH2 converters' skew, a gain ratio (the bench unit's,
// or another range's, measured live) and a 3-code offset reads
// within a code of the tone (away from the window's ends) after the merge, the offset measured live
// from a slow signal's records; without the merge the error is several
// codes.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func TestQuadMerge(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 5))
	for _, c := range []struct {
		ch    int
		ratio float64
	}{{0, quadGainRatio}, {1, quadGainRatio}, {0, .97}, {1, 1.04}} {
		ch, ratio := c.ch, c.ratio
		b, _ := quadBoard(ch)
		b.armedPlan = hal.Plan{Request: hal.Request{Channels: []int{ch}}, AcqDecim: 1, SampleS: 1e-9}
		b.cond.scale = [2]float64{.1, .1}
		for range 16 { // a slow signal, each record from its own phase: flat neighbours to measure the offset on
			x, _ := quadSignal(ch, 8192, 40, 1e-4, 2*math.Pi*rng.Float64(), ratio, 3, .3, rng)
			f := quadFrame(len(x))
			copy(f.Codes8(ch), x)
			b.conditionQuad(sample.Main, 0, f)
		}
		if !b.cond.quad.ready || math.Abs(b.cond.quad.delta-3) > .2 {
			t.Fatalf("C%d: offset %+.2f (ready %v), want +3", ch+1, b.cond.quad.delta, b.cond.quad.ready)
		}
		if g := b.cond.quad.gain(); !b.cond.quad.ratioKnown || math.Abs(g-ratio) > .003 {
			t.Fatalf("C%d: gain ratio %.4f (known %v), want %.4f", ch+1, g, b.cond.quad.ratioKnown, ratio)
		}
		x, truth := quadSignal(ch, 4096, 60, .325, 0, ratio, 3, 0, rng)
		f := quadFrame(len(x))
		copy(f.Codes8(ch), x)
		b.conditionQuad(sample.Main, 0, f)
		q := f.Precision(ch)
		var raw, merged float64
		// the window's first and last quadSlope samples take a shorter
		// slope; a screen window's margin keeps them off the screen
		for k := len(quadSlope) + 1; k+len(quadSlope)+1 < len(x); k++ {
			raw = max(raw, math.Abs(float64(x[k])-truth[k]))
			merged = max(merged, math.Abs(float64(q[k])/256-truth[k]))
			if d := int(f.Codes8(ch)[k]) - int((q[k]+128)>>8); d != 0 {
				t.Fatalf("C%d sample %d: code %d, the merged word %d rounded is not it", ch+1, k, f.Codes8(ch)[k], q[k])
			}
		}
		if merged > 1 || raw < 3 {
			t.Fatalf("C%d at a ratio of %g: largest error %.2f codes merged, %.2f raw", ch+1, ratio, merged, raw)
		}
		if f.Precision(1 - ch)[0] != quadIdle<<8 {
			t.Fatalf("C%d: the idle trace's precision %d", ch+1, f.Precision(1 - ch)[0])
		}
	}
}

// The one-channel mode runs in both ranges: the routing is measured in the
// attenuated range too (spec 06 section 3), so every V/div plans it.
// TRLC-LINKS: REQ-SDS-293
func TestQuadInBothRanges(t *testing.T) {
	b, _ := quadBoard(0)
	fe := &vdivFE{}
	b.SetFrontEnd(fe)
	for _, vdiv := range []float64{.01, .2, .5, 2, 10} {
		fe.vdiv, fe.probe = vdiv, 1
		p, err := b.Planner().Plan(hal.Request{Channels: []int{0}, TimePerDivS: 50e-9})
		if err != nil {
			t.Fatal(err)
		}
		if !quadPlan(p) {
			t.Errorf("%g V/div: no one-channel mode", vdiv)
		}
	}
}

// Each converter path's interleave calibration applies in the one-channel
// mode: a merged record whose even samples carry the CH1 converters' core
// offsets and odd ones the CH2 converters' reads flat once split, corrected
// and merged again, at any rotation; a window too short for the
// calibration keeps its codes.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func TestQuadLanes(t *testing.T) {
	b, _ := quadBoard(0)
	cal := &InterleaveCalibration{Vdiv: [2]float64{2, 2}, Offset: [2][5]float64{{3, -6, -7, 5, 5}, {-2, -1, 0, 1, 2}}}
	b.SetInterleaveCalibration(cal)
	b.cond.scale = [2]float64{.1, .1}
	for r := range 5 {
		n := 8192
		x := make([]uint8, n)
		for k := range x {
			base := 100 + (k/10)%50
			x[k] = uint8(base + int(cal.Offset[k&1][(k/2+r)%5]))
		}
		q := make([]uint16, n)
		if !b.quadLanes(0, x, q) {
			t.Fatalf("rotation %d: the calibration did not apply", r)
		}
		for k := range q {
			if want := uint16(100+(k/10)%50) << 8; q[k] != want {
				t.Fatalf("rotation %d, sample %d: %d, want %d", r, k, q[k], want)
			}
		}
	}
	x := make([]uint8, 1000)
	q := make([]uint16, len(x))
	x[7] = 131
	if b.quadLanes(0, x, q) || q[7] != 131<<8 {
		t.Fatalf("a short window: calibrated, or its codes changed (%d)", q[7])
	}
}

// One channel shown at the two-channel rate says what reads the other: a
// bus trigger, a trigger on the other channel; nothing in the one-channel
// mode, with two channels, or on a decimated record.
// TRLC-LINKS: REQ-SDS-293
func TestRateNoteSaysWhatHoldsTheRate(t *testing.T) {
	bus := hal.TriggerSpec{Stages: []hal.TrigStage{{Node: hal.NodeProtocol, Source: hal.Source{Kind: hal.Analog}, Proto: &prototrig.Bus{Levels: [2]float64{.1, .1}, Request: prototrig.SerialParams{Proto: core.SerSPI, HaveThr: true, Addr: -1, RW: 2, ChB: 1, SPIClockHz: 2e5, MSB: true, Bytes: []int{0x48}}}}}}
	uart := hal.TriggerSpec{Stages: []hal.TrigStage{{Node: hal.NodeProtocol, Source: hal.Source{Kind: hal.Analog}, Proto: &prototrig.Bus{Levels: [2]float64{.1, .1}, Request: prototrig.SerialParams{Proto: core.SerUART, HaveThr: true, ChB: 1, Addr: -1, RW: 2, Baud: 115200, Bits: 8, Bytes: []int{0x55}}}}}}
	for _, c := range []struct {
		name  string
		chans []int
		tdiv  float64
		trig  hal.TriggerSpec
		want  string
	}{
		{"its own trigger", []int{0}, 50e-9, edgeOn(0), ""},
		{"free run", []int{0}, 50e-9, hal.TriggerSpec{Stages: edgeOn(0).Stages, FreeRun: true}, ""},
		{"trigger on the hidden channel", []int{0}, 50e-9, edgeOn(1), "trigger"},
		{"bus trigger of its one line", []int{0}, 50e-9, uart, ""},
		{"bus trigger", []int{0}, 50e-9, bus, "bus trigger"},
		{"both channels", []int{0, 1}, 50e-9, bus, ""},
		{"decimated", []int{0}, 5e-3, edgeOn(1), ""},
	} {
		b, _ := quadBoard(0)
		b.trig.caps.UART, b.trig.caps.SPI = true, true
		p, err := b.Planner().Plan(hal.Request{Channels: c.chans, TimePerDivS: c.tdiv})
		if err == nil {
			err = b.Acquirer().Configure(p)
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err := b.Trigger().Program(c.trig); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		noter, ok := b.Acquirer().(hal.RateNoter)
		if !ok {
			t.Fatalf("%s: the acquirer notes no rate", c.name)
		}
		if got := noter.RateNote(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A whole record of the one-channel mode is conditioned with the owner's
// heartbeat beating all through it: 2 M samples take seconds on a busy unit,
// longer than its supervisor waits.
// TRLC-LINKS: REQ-SDS-025, REQ-SDS-293
func TestAWholeQuadRecordBeats(t *testing.T) {
	const n = 1 << 21
	b, _ := quadBoard(0)
	b.armedPlan = hal.Plan{Request: hal.Request{Channels: []int{0}}, AcqDecim: 1, SampleS: 1e-9}
	b.cond.scale = [2]float64{.1, .1}
	beats := 0
	b.SetBeat(func() { beats++ })
	b.conditionQuad(sample.Main, 0, quadFrame(n))
	if want := 2 * n / beatSamples; beats < want {
		t.Errorf("%d beats in a record of %d samples, want %d: one in every %d of its two passes", beats, n, want, beatSamples)
	}
}

// A clipped trace stays at its rail in the one-channel mode, at any gain
// ratio and offset the estimate believes: the merge's product fits the
// scope's 32-bit int. Only a 32-bit build shows it (GOARCH=386).
// TRLC-LINKS: REQ-SDS-293
func TestQuadClippedStaysAtItsRail(t *testing.T) {
	const n = 64
	for _, ch := range []int{0, 1} {
		for _, ratio := range []float64{1 - quadMaxGain, .99, 1, 1.01, 1 + quadMaxGain} {
			for _, rail := range []int{0, 255} {
				near := func(v uint16) bool { return math.Abs(float64(v)/256-float64(rail)) <= 128*quadMaxGain*1.1+1 }
				x, out := make([]uint16, n), make([]uint16, n)
				for k := range x {
					x[k] = uint16(rail << 8)
				}
				quadMerge(ch, x, out, ratio, 0, true, func() {})
				for k, v := range out {
					if !near(v) {
						t.Fatalf("C%d at a ratio of %g: sample %d of a trace at code %d reads code %d", ch+1, ratio, k, rail, v>>8)
					}
				}
				// an envelope's extremes a code inside the rails, which its
				// merge corrects
				b, _ := quadBoard(ch)
				b.cond.quad = quadEstimator{ratio: ratio, ratioKnown: true, ready: true}
				f := quadFrame(n)
				for path := range 2 {
					for k := range n {
						f.Codes8(path)[k] = uint8(max(1, min(254, rail)))
					}
				}
				b.mergeQuadEnvelope(ch, f)
				for k, v := range f.Precision(ch) {
					if !near(v) {
						t.Fatalf("C%d at a ratio of %g: envelope code %d beside rail %d reads code %d", ch+1, ratio, k, rail, v>>8)
					}
				}
			}
		}
	}
}

// Another V/div starts the one-channel mode's fit over, and its first records
// are merged with the corrections of the range before until it is made.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func TestQuadFollowsTheRange(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	b, _ := quadBoard(0)
	cpl, vdiv, off := hal.DC, .1, 0.
	b.SetFrontEnd(couplingFrontEnd{cpl: &cpl, vdiv: &vdiv, off: &off})
	arm := func() {
		t.Helper()
		if err := b.Acquirer().Arm(); err != nil {
			t.Fatal(err)
		}
		b.armedPlan = hal.Plan{Request: hal.Request{Channels: []int{0}}, AcqDecim: 1, SampleS: 1e-9}
	}
	records := func(n int, delta float64) {
		for range n {
			x, _ := quadSignal(0, 8192, 40, 1e-4, 2*math.Pi*rng.Float64(), quadGainRatio, delta, .3, rng)
			f := quadFrame(len(x))
			copy(f.Codes8(0), x)
			b.conditionQuad(sample.Main, 0, f)
		}
	}
	arm()
	records(16, 3)
	q := &b.cond.quad
	if !q.ready || math.Abs(q.delta-3) > .2 {
		t.Fatalf("offset %+.2f (ready %v), want +3", q.delta, q.ready)
	}
	n := q.n
	vdiv = 1
	arm()
	records(1, -2)
	if q.n >= n || q.scale != 1 {
		t.Fatalf("the fit of 0.1 V/div goes on at 1 V/div (range %g, weight %g after %g)", q.scale, q.n, n)
	}
	if !q.ready {
		t.Fatal("the first record at another range is merged without corrections")
	}
	records(15, -2)
	if math.Abs(q.delta+2) > .2 {
		t.Fatalf("offset %+.2f at the new range, want -2: the old range's records count", q.delta)
	}
}

// The one-channel mode measured on one channel corrects no other one: its records and
// its envelopes start with the default gain and no offset.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func TestQuadOfAnotherChannelStartsAfresh(t *testing.T) {
	for _, bucket := range []uint32{0, 4} {
		b, _ := quadBoard(1)
		b.armedPlan = hal.Plan{Request: hal.Request{Channels: []int{1}}, AcqDecim: 1, SampleS: 1e-9}
		b.cond.quad = quadEstimator{ch: 0, ratio: 1.08, ratioKnown: true, delta: 12, ready: true}
		f := quadFrame(1024)
		for path := range 2 {
			for k := range f.Codes8(path) {
				f.Codes8(path)[k] = 160
			}
		}
		if b.conditionQuad(sample.Main, bucket, f); b.cond.quad.ch != 1 || b.cond.quad.ready || b.cond.quad.ratioKnown {
			t.Errorf("bucket %d: C1's estimate stands: channel %d, ready %v", bucket, b.cond.quad.ch, b.cond.quad.ready)
		}
		for k, v := range f.Precision(1) {
			if v != 160<<8 {
				t.Fatalf("bucket %d: sample %d of a flat line at code 160 reads %.2f", bucket, k, float64(v)/256)
			}
		}
	}
}

// A trigger that is refused leaves the capture as it was: the one-channel mode goes on
// at 1 GS/s with the trigger it had.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-293
func TestARefusedTriggerChangesNoCapture(t *testing.T) {
	b, _ := quadBoard(0)
	plan, err := b.Planner().Plan(hal.Request{Channels: []int{0}, TimePerDivS: 50e-9})
	if err != nil || !quadPlan(plan) {
		t.Fatalf("no one-channel plan: %+v, %v", plan, err)
	}
	if err := b.Acquirer().Configure(plan); err != nil {
		t.Fatal(err)
	}
	if err := b.Trigger().Program(edgeOn(0)); err != nil {
		t.Fatal(err)
	}
	reads, cfg := b.trig.reads, b.Staged()
	bad := edgeOn(1)
	bad.Stages[0].Node = hal.NodePulse // the general image has no qualifier
	if err := b.Trigger().Program(bad); err == nil {
		t.Fatal("taken")
	}
	if !quadPlan(b.plan) || b.trig.reads != reads || b.trig.bus || b.Staged() != cfg {
		t.Errorf("one channel %v, the trigger reads %d (was %d)", quadPlan(b.plan), b.trig.reads, reads)
	}
}
