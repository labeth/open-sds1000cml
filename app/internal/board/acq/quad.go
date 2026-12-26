// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"fmt"
	"math"
	"slices"

	"github.com/labeth/open-dso-core/dsp"
	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/prototrig"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// The one-channel 1 GS/s mode (spec 03 section 1): with one channel on, in
// real time at the full rate, the relay word routes that channel to the
// other channel's converters too (spec 06 section 3, bit 7). The CH1
// converters sample on the even nanoseconds and the CH2 converters on the
// odd ones, so a raw word's four bytes, recorded as ever, are the channel's
// samples 1 ns apart in time order: twice the rate and twice the samples of
// a channel, with no fabric change. The fabric's trigger still reads each
// converter path's 500 MS/s stream, so the mode runs only while the trigger
// reads the shown channel alone. SetOneChannelMode turns it off.

// The merge's corrections of the CH2 converters against the CH1 converters,
// measured on the bench unit (spec 03 section 1): the CH2 cores sample
// quadSkewNs after the CH1 cores, not 1 ns. The gain ratio at the range in
// use and the offset between the two halves are measured live
// (quadEstimator); quadGainRatio stands until the gain is: the bench unit's
// measured 0.99 to 1.005 from 100 mV/div to 2 V/div (the issue's 1.018 at
// 200 mV/div read 1.003 there).
const (
	quadSkewNs    = 0.976
	quadGainRatio = 1.0
	// quadMidCode is the code the converters' gain is taken about.
	quadMidCode = 128
	// quadGainBits is the fraction bits of the merge's gain. A sample lies up
	// to 2^15 (128 codes in Q8.8) from quadMidCode, so its product with a gain
	// below 2 fits the ARM's 32-bit int at 15; at 16 a rail times a gain
	// of 1.01 wrapped to the other rail.
	quadGainBits = 15
	// quadIndexStep is the samples of a record word, which the trigger's
	// index names.
	quadIndexStep = 4
	// fullRateS is the two-channel full rate's sample interval.
	fullRateS = 2e-9
)

// quadSetter is a front end with the one-channel mode's relay routing
// (*analog.FrontEnd).
type quadSetter interface {
	SetQuad(on bool, ch int)
}

// SetOneChannelMode turns the one-channel 1 GS/s mode on (the default) or
// off; off, one channel samples at the two-channel rate. ANY.
// TRLC-LINKS: REQ-SDS-293
func (b *Board) SetOneChannelMode(on bool) { b.quadOff.Store(!on) }

// OneChannelMode reports whether the one-channel mode may be planned. ANY.
// TRLC-LINKS: REQ-SDS-293
func (b *Board) OneChannelMode() bool { return !b.quadOff.Load() }

// quadFor reports whether request r, planned at the full rate, runs in the
// one-channel mode: one channel, real time, in either range (the routing
// is measured in both, spec 06 section 3), the trigger reading that channel
// alone, the mode on. trig is the trigger committed with the plan, nil when
// none is: then the one wanted now decides (SetWantedTrigger).
// TRLC-LINKS: REQ-SDS-293
func (b *Board) quadFor(r hal.Request, trig *hal.TriggerSpec) bool {
	if b.quadOff.Load() || b.feDead.Load() || len(r.Channels) != 1 || r.Mode == hal.RollMode || r.Mode == hal.Stream {
		return false
	}
	ch := r.Channels[0]
	if ch < 0 || ch > 1 {
		return false
	}
	reads := b.trig.reads
	switch {
	case trig != nil: // the one committed with this plan
		reads = triggerReads(*trig)
	case b.wantTrig != nil:
		reads = triggerReads(b.wantTrig())
	}
	return reads == ch || reads == quadAnyTrigger
}

// SetWantedTrigger attaches the trigger the instrument is asked for now, which
// a plan nobody commits (a look ahead) is made for; a committed plan names its
// own (hal.Request.Trigger). nil: the trigger programmed last.
// OWNER.
// TRLC-LINKS: REQ-SDS-293
func (b *Board) SetWantedTrigger(fn func() hal.TriggerSpec) { b.wantTrig = fn }

// triggerReads is the one channel trigger s reads, or -1 when it reads
// none or more than one, or one the mode cannot vouch for: a free-running
// trigger reads none, so any channel may be shown; otherwise every stage is
// an edge, pulse, slope, runt, timeout or video node, or a bus of one line,
// on one analog channel, with no gate, pattern or zone on another channel.
// The fabric matches a bus or a zone on the converter path of its own
// channel, whose 500 MS/s stream the mode leaves as it is.
// TRLC-LINKS: REQ-SDS-293
func triggerReads(s hal.TriggerSpec) int {
	if s.FreeRun {
		return quadAnyTrigger
	}
	ch := -1
	stages := s.Stages
	if s.Reset != nil {
		stages = append(slices.Clip(stages), *s.Reset)
	}
	for i := range stages {
		on := stageReads(&stages[i])
		if on < 0 || ch >= 0 && on != ch {
			return -1
		}
		ch = on
	}
	return ch
}

// stageReads is the one channel stage g reads, -1 for none or more.
// TRLC-LINKS: REQ-SDS-293
func stageReads(g *hal.TrigStage) int {
	ch := g.Source.Index
	switch g.Node { //nolint:exhaustive // the other nodes read more than one line, or lines the mode cannot vouch for
	case hal.NodeEdge, hal.NodePulse, hal.NodeSlope, hal.NodeRunt, hal.NodeTimeout, hal.NodeVideo:
		if g.Proto != nil {
			return -1
		}
	case hal.NodeProtocol:
		bus, ok := busOf(g.Proto)
		if !ok || prototrig.TwoLine(bus.Request.Proto) {
			return -1
		}
		ch = bus.Request.ChA
	default:
		return -1
	}
	if g.Gate != nil || g.Pattern != nil || g.Source.Kind != hal.Analog || ch < 0 || ch > 1 ||
		slices.ContainsFunc(g.Zones, func(z hal.Zone) bool { return z.Source.Index != ch }) {
		return -1
	}
	return ch
}

// quadAnyTrigger is triggerReads' answer for a trigger that reads no
// channel.
const quadAnyTrigger = -2

// RateNote is what holds one channel in real time at the two-channel rate:
// the trigger, which reads both converter paths or the other channel's. "" with the mode on or turned off, two channels, or a record the
// mode has no rate for. OWNER.
// TRLC-LINKS: REQ-SDS-293
func (a *acquirerFacet) RateNote() string {
	b := (*Board)(a)
	r := b.plan.Request
	if len(r.Channels) != 1 || quadPlan(b.plan) || b.plan.AcqDecim != 1 || r.Mode == hal.RollMode || r.Mode == hal.Stream {
		return ""
	}
	switch reads := b.trig.reads; {
	case b.quadOff.Load(), reads == quadAnyTrigger, reads == r.Channels[0]:
		return "" // nothing reads the other channel
	case b.trig.bus:
		return "bus trigger"
	}
	return "trigger"
}

// quadPlan reports whether plan p is the one-channel mode's: a full-rate
// plan of one channel at half the two-channel sample interval.
// TRLC-LINKS: REQ-SDS-293
func quadPlan(p hal.Plan) bool {
	return p.AcqDecim == 1 && len(p.Request.Channels) == 1 && p.Request.Channels[0] >= 0 && p.Request.Channels[0] <= 1 &&
		p.SampleS > 0 && p.SampleS < .75*fullRateS
}

// twoChannelPlan is one-channel plan p at the two-channel rate: the same
// time span in half the samples.
// TRLC-LINKS: REQ-SDS-293
func twoChannelPlan(p hal.Plan) hal.Plan {
	p.SampleS, p.Depth, p.WinSamples, p.Note = 2*p.SampleS, p.Depth/2, p.WinSamples/2, ""
	p.Request.Depth = min(p.Request.Depth, p.Depth)
	return p
}

// quadFrontEnd sets the front end's one-channel routing for the capture
// that follows (on channel ch, or off); the front end writes it with its
// next words when it changed.
// TRLC-LINKS: REQ-SDS-293
func (b *Board) quadFrontEnd(on bool, ch int) {
	if b.frontEnd == nil || b.feDead.Load() && b.now().Sub(b.feTried) < feAgain {
		return
	}
	if q, ok := b.frontEnd.FrontEnd.(quadSetter); ok {
		q.SetQuad(on, ch)
	}
}

// armedQuadCh is the channel of the armed plan's one-channel mode (0 when
// it is off: a record says itself whether it is one, Metadata.Quad).
// TRLC-LINKS: REQ-SDS-293
func (b *Board) armedQuadCh() int {
	if quadPlan(b.armedPlan) {
		return b.armedPlan.Request.Channels[0]
	}
	return 0
}

// quadRecord marks record m as the one-channel mode's when the armed plan
// was: four samples a word at twice the rate.
// TRLC-LINKS: REQ-SDS-293
func (b *Board) quadRecord(m sramcapture.Metadata) sramcapture.Metadata {
	if quadPlan(b.armedPlan) && m.SamplesPerWord == 2 && m.FractionBits == 0 && m.Decimation <= 1 {
		m.Quad, m.SamplesPerWord, m.SampleRateHz = true, 4, 2*m.SampleRateHz
	}
	return m
}

// The CH2 path against the CH1 path in the one-channel mode, measured from
// the mode's own records. At a sample whose neighbours (the other path's)
// agree within a code, the signal is flat at their level L, and
// u = +-(2x[k] - x[k-1] - x[k+1]) (+ on the CH2 path's samples, the odd
// ones: a frame starts on a word) is 2(r - 1)(L - mid) + 2d plus noise, r
// the CH2 path's gain over the CH1 path's and d its offset in codes. A line
// fitted to u over L gives both; a record with no spread of flat levels
// (a sine too fast to be flat) gives the offset at the gain known. A
// change of channel or range starts afresh.
const (
	// quadMinTerms is the flat terms a frame needs to count, quadReady the
	// terms before the estimate is used.
	quadMinTerms = 256
	quadReady    = 4096
	// quadKeep is the share of the past each counted frame keeps.
	quadKeep = .9
	// quadMaxOffset bounds a believed offset, codes; quadMaxGain a believed
	// ratio's distance from 1.
	quadMaxOffset = 12
	quadMaxGain   = .08
	// quadMinLevels is the least spread (standard deviation, codes) of the
	// flat levels a gain is fitted on.
	quadMinLevels = 12
	// quadMeasure bounds the samples of a frame the estimate reads,
	// quadOutlier a term it counts.
	quadMeasure = 1 << 12
	quadOutlier = 32
)

// quadEstimator is the one-channel mode's running fit of the CH2 path
// against the CH1 path.
type quadEstimator struct {
	// the fit's running sums: weight, L, L^2, u, L u (L about quadMidCode)
	n, sl, sll, su, slu float64
	ch                  int
	scale               float64
	delta               float64 // the CH2 path's offset, codes
	ready               bool
	ratio               float64 // the CH2 path's gain over the CH1 path's
	ratioKnown          bool
}

// gain is the CH2 path's gain over the CH1 path's: the measured ratio, or
// quadGainRatio until it is.
// TRLC-LINKS: REQ-SDS-293
func (q *quadEstimator) gain() float64 {
	if q.ratioKnown {
		return q.ratio
	}
	return quadGainRatio
}

// caption is the merge's corrections as a frame's filter note: the gain
// ratio and offset of the CH2 path against the CH1 path, measured or not
// yet.
// TRLC-LINKS: REQ-SDS-293
func (q *quadEstimator) caption() string {
	g := fmt.Sprintf("gain ratio %.3f", q.gain())
	if !q.ratioKnown {
		g += " (default)"
	}
	o := "offset being measured"
	if q.ready {
		o = fmt.Sprintf("offset %+.1f codes", q.delta)
	}
	return "one channel on both converters, merged at 1 GS/s; CH2 path " + g + ", " + o
}

// observe adds the merged Q8.8 words x of channel ch at range scale
// (V/div) to the fit, starting afresh on another channel or range. The
// corrections of the range before stand until the new one's are measured: they
// are nearer than none, which draws the two paths as a comb.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func (q *quadEstimator) observe(ch int, scale float64, x []uint16) {
	if ch != q.ch || scale != q.scale {
		was := *q
		*q = quadEstimator{ch: ch, scale: scale}
		if ch == was.ch {
			q.delta, q.ready, q.ratio, q.ratioKnown = was.delta, was.ready, was.ratio, was.ratioKnown
		}
	}
	// integer sums of the frame's terms, in Q8.8: the scope's floating
	// point is slow
	const one, lo, hi = 256, 256, 254 << 8 // a code; the converter's rails
	var n, sl, sll, su, slu int64
	for k := 1; k+1 < len(x) && k < quadMeasure; k++ {
		a, c := int64(x[k-1]), int64(x[k+1])
		if a-c > one || c-a > one || a < lo || a > hi || c < lo || c > hi {
			continue
		}
		u := 2*int64(x[k]) - a - c
		if u > quadOutlier*one || u < -quadOutlier*one {
			continue
		}
		if k&1 == 0 {
			u = -u
		}
		l := a + c - 2*quadMidCode*one // twice L
		n++
		sl += l
		sll += l * l
		su += u
		slu += l * u
	}
	if n < quadMinTerms {
		return
	}
	q.n = q.n*quadKeep + float64(n)
	q.sl = q.sl*quadKeep + float64(sl)/(2*one)
	q.sll = q.sll*quadKeep + float64(sll)/(4*one*one)
	q.su = q.su*quadKeep + float64(su)/one
	q.slu = q.slu*quadKeep + float64(slu)/(2*one*one)
	if q.n < quadReady {
		return
	}
	ml, mu := q.sl/q.n, q.su/q.n
	if v := q.sll/q.n - ml*ml; v >= quadMinLevels*quadMinLevels {
		if r := 1 + (q.slu/q.n-ml*mu)/v/2; math.Abs(r-1) <= quadMaxGain {
			q.ratio, q.ratioKnown = r, true
		}
	}
	q.delta = max(-quadMaxOffset, min(quadMaxOffset, (mu-2*(q.gain()-1)*ml)/2))
	q.ready = true
}

// quadMerge writes channel ch's merged Q8.8 words x into out, which may be
// x, the
// other path's half brought to ch's own path: its gain (ratio, the CH2
// path's over the CH1 path's) about quadMidCode, then its timing
// (quadSkewNs) from its neighbours' slope; its offset (delta, the CH2
// path's less the CH1 path's, codes) is taken off when known.
// beat hears every beatSamples samples of a pass: a whole record of 2 M samples
// takes over a second, and more on a busy core.
// TRLC-LINKS: REQ-SDS-293
func quadMerge(ch int, x, out []uint16, ratio, delta float64, known bool, beat func()) {
	// the other path's samples: odd on C1 (the CH2 converters), even on C2
	other := 1 - ch&1
	gain := 1 / ratio
	shift := -delta / ratio // the CH2 path's offset taken off
	if ch&1 == 1 {
		gain, shift = ratio, delta
	}
	if !known {
		shift = 0
	}
	// in fixed point, the scope's floating point being slow: the gain in
	// 2^-quadGainBits, the offset in Q8.8
	g := int(math.Round(gain * (1 << quadGainBits)))
	base := quadMidCode<<8 + int(math.Round(shift*256))
	for k, v := range x {
		if k%beatSamples == beatSamples-1 {
			beat()
		}
		w := int(v)
		if k&1 == other {
			w = base + (int(v)-quadMidCode<<8)*g>>quadGainBits
		}
		out[k] = clampQ88(w)
	}
	// the CH2 cores sample (1 - quadSkewNs) ns early on C1, the CH1 cores
	// as late on C2, against the shown channel's own samples: the slope a
	// nanosecond from the merged samples around (quadSlope), or half the
	// nearest two's difference at the ends, times that lead
	lead := 1 - quadSkewNs
	if ch&1 == 1 {
		lead = -lead
	}
	var taps [len(quadSlope)]int // lead times the differentiator, in 2^-16
	for m, c := range quadSlope {
		taps[m] = int(math.Round(lead * c * (1 << 16)))
	}
	edge := int(math.Round(lead / 2 * (1 << 16)))
	n := len(x)
	for k := other; k < n; k += 2 {
		if k == 0 || k+1 >= n {
			continue
		}
		if k%beatSamples <= 1 {
			beat()
		}
		var d int
		if k >= len(taps) && k+len(taps) < n {
			for m, t := range taps {
				d += t * (int(out[k+m+1]) - int(out[k-m-1]))
			}
		} else {
			d = edge * (int(out[k+1]) - int(out[k-1]))
		}
		out[k] = clampQ88(int(out[k]) + d>>16)
	}
}

// beatSamples is the samples of a record's processing between two beats of
// the owner's heartbeat.
const beatSamples = 1 << 16

// clampQ88 is Q8.8 value w within the converter's range.
// TRLC-LINKS: REQ-SDS-293
func clampQ88(w int) uint16 {
	return uint16(max(0, min(0xffff, w)))
}

// quadSlope is the merged samples' differentiator, taps at +-1..+-8 ns: the
// ideal (-1)^(m+1)/m under a Blackman half-window, within 0.1% of the
// slope to 350 MHz. The taps at even distances are the other path's own,
// not yet retimed: their error is the skew's square, negligible.
var quadSlope = func() (c [8]float64) {
	for i := range c {
		m := float64(i + 1)
		w := .42 + .5*math.Cos(math.Pi*m/9) + .08*math.Cos(2*math.Pi*m/9)
		c[i] = w / m
		if i%2 == 1 {
			c[i] = -c[i]
		}
	}
	return c
}()

// quadLanes writes merged codes x of channel ch into Q8.8 words q with
// each converter path's interleave calibration applied: the CH1 path's codes
// (even) and the CH2 path's (odd) are 500 MS/s records, each corrected as its
// converter's record is (InterleaveCalibration.Apply), at ch's range. They are
// corrected where they lie: a record of 2 M samples has no room for halves of
// its own. False: no calibration, or it does not apply to this window (too
// short, its phase unmatched), and q holds the codes as they are.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func (b *Board) quadLanes(ch int, x []uint8, q []uint16) bool {
	c := &b.cond
	q = q[:len(x)]
	if c.cal != nil && c.cal.applyLanes(x, q, c.scale[ch&1], b.beat) {
		return true
	}
	for k, v := range x {
		q[k] = uint16(v) << 8
	}
	return false
}

// applyLanes is Apply on the two paths' records interleaved in x, both at a
// scale, into q; the codes stay. false: q is as it was.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func (c *InterleaveCalibration) applyLanes(x []uint8, q []uint16, scale float64, beat func()) bool {
	half := len(x) / 2
	if half < 2000 {
		return false
	}
	sums, count := laneSums(x[:2*half])
	rotation, found := c.rotationOf(sums, count, half)
	if !found {
		return false
	}
	c.buildTables()
	beat()
	correctLanes(x, q, c.tableAt(0, scale), c.tableAt(1, scale), rotation%5)
	if len(x)&1 == 1 { // of no pair
		q[len(x)-1] = uint16(x[len(x)-1]) << 8
	}
	for path := range 2 {
		if c.TimingVdiv[path] > 0 && scale == c.TimingVdiv[path] {
			beat()
			correctLaneAperture(q[path:2*half], c.TimingNs[path], rotation)
		}
	}
	return true
}

// laneSums is phaseSums of both paths' codes, the even and the odd of x.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
//
//go:noinline
func laneSums(x []uint8) (sums [2][5]uint32, count [2][5]int) {
	var s, clips [10]uint32
	turns := 0
	for len(x) >= 10 {
		t := (*[10]uint8)(x)
		railed := false
		for k, v := range t {
			s[k] += uint32(v)
			railed = railed || v-1 >= 254
		}
		if railed { // taken back, which is rare
			for k, v := range t {
				if v-1 >= 254 {
					clips[k]++
					s[k] -= uint32(v)
				}
			}
		}
		turns++
		x = x[10:]
	}
	for k := range s {
		sums[k&1][k>>1], count[k&1][k>>1] = s[k], turns-int(clips[k])
	}
	for k, v := range x {
		if v-1 < 254 {
			sums[k&1][k>>1] += uint32(v)
			count[k&1][k>>1]++
		}
	}
	return sums, count
}

// correctLanes is correctPhases of both paths' codes x, even by table t0 and
// odd by t1, into q; the codes stay.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
//
//go:noinline
func correctLanes(x []uint8, q []uint16, t0, t1 *[5][256]uint16, rot int) {
	var t [10]*[256]uint16
	for k := range 5 {
		t[2*k], t[2*k+1] = &t0[(rot+k)%5], &t1[(rot+k)%5]
	}
	n := len(x) &^ 1
	xs, qs := x[:n], q[:n]
	for len(xs) >= 10 && len(qs) >= 10 {
		a, d := (*[10]uint8)(xs), (*[10]uint16)(qs)
		d[0], d[1], d[2], d[3], d[4] = t[0][a[0]], t[1][a[1]], t[2][a[2]], t[3][a[3]], t[4][a[4]]
		d[5], d[6], d[7], d[8], d[9] = t[5][a[5]], t[6][a[6]], t[7][a[7]], t[8][a[8]], t[9][a[9]]
		xs, qs = xs[10:], qs[10:]
	}
	for k := range xs {
		qs[k] = t[k][xs[k]]
	}
}

// correctLaneAperture is correctAperture of the path whose words are the even
// ones of q.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func correctLaneAperture(q []uint16, delayNs [5]float64, rotation int) {
	n := (len(q) + 1) / 2
	if n < 5 {
		return
	}
	var half [5]float64
	for k, d := range delayNs {
		half[k] = d / 2
	}
	ph := (2 + rotation) % 5
	prev2, prev1 := float64(q[0]), float64(q[2])
	for i := 4; i < 2*(n-2); i += 2 {
		current := float64(q[i])
		derivative := (prev2 - 8*prev1 + 8*float64(q[i+2]) - float64(q[i+4])) / 12
		corrected := math.Round(current + half[ph]*derivative)
		switch {
		case corrected <= 0:
			q[i] = 0
		case corrected >= 65535:
			q[i] = 65535
		default:
			q[i] = uint16(corrected)
		}
		prev2, prev1 = prev1, current
		if ph++; ph == 5 {
			ph = 0
		}
	}
}

// conditionQuad conditions a frame of the one-channel mode: an envelope's
// shown trace put in time order; a full-rate window merged into precision
// words (the screen's window measures the paths' offset first), the idle
// trace's precision words mid-scale beside.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-016, REQ-SDS-293
func (b *Board) conditionQuad(role sample.Role, bucket uint32, f *sample.Frame) {
	c := &b.cond
	ch := b.armedQuadCh()
	n := f.Len()
	if c.quad.ch != ch { // what the other channel measured is not this one's
		c.quad = quadEstimator{ch: ch, scale: c.scale[ch]}
	}
	if bucket != 0 {
		b.mergeQuadEnvelope(ch, f)
		if role == sample.Main {
			f.Content = sample.PeakPairs
			f.Cond.Filter = fmt.Sprintf("peak-detect display readout, %d words per bucket; one channel on both converters", bucket)
			if c.cal != nil {
				f.Cond.Filter += "; converter offsets removed from the extremes"
			}
		}
		return
	}
	shown := core.QBuffer(f.Precision(ch), n)
	lanes := b.quadLanes(ch, f.Codes8(ch)[:n], shown)
	if role == sample.Main {
		c.quad.observe(ch, c.scale[ch], shown)
	}
	b.beat()
	quadMerge(ch, shown, shown, c.quad.gain(), c.quad.delta, c.quad.ready, b.beat)
	// the codes the screen, measurements and readout take are the merged
	// words rounded, as a two-channel record's calibration leaves them
	dsp.RoundQ8(f.Codes8(ch)[:n], shown)
	f.Traces[ch].Precision = shown
	if !f.Traces[1-ch].Absent() {
		idle := core.QBuffer(f.Precision(1-ch), n)
		for k := range idle {
			idle[k] = quadIdle << 8
		}
		f.Traces[1-ch].Precision = idle
	}
	f.Cond.Filter = c.quad.caption()
	if !lanes {
		f.Cond.Filter += "; interleave calibration bypassed"
	}
}

// mergeQuadEnvelope merges an envelope frame f of the one-channel mode on
// channel ch, whose traces hold each converter path's (min, max) pairs
// (writeQuad): each path's extremes lose its converters' offsets
// (DebiasEnvelope, as a two-channel envelope's), the other path's are
// matched to the shown channel's own path (the gain ratio and offset of
// quadEstimator, as quadMerge), and the shown trace takes the lower
// minimum and the higher maximum, its precision words with it, in time
// order; the other trace reads quadIdle.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-016, REQ-SDS-293
func (b *Board) mergeQuadEnvelope(ch int, f *sample.Frame) {
	c := &b.cond
	ch &= 1
	n := f.Len()
	p := [2][]uint8{f.Codes8(0)[:n], f.Codes8(1)[:n]}
	c.quadEnvQ = core.QBuffer(c.quadEnvQ, 2*n)
	q := [2][]uint16{c.quadEnvQ[:n], c.quadEnvQ[n : 2*n]}
	for path := range 2 {
		if c.cal != nil {
			c.cal.DebiasEnvelope(path, p[path], q[path], false)
			continue
		}
		for k, v := range p[path] {
			q[path][k] = uint16(v) << 8
		}
	}
	// the other path matched to the shown channel's own (quadMerge's
	// correction); rails stay rails
	gain, shift := 1/c.quad.gain(), -c.quad.delta/c.quad.gain()
	if ch == 1 {
		gain, shift = c.quad.gain(), c.quad.delta
	}
	if !c.quad.ready {
		shift = 0
	}
	g := int(math.Round(gain * (1 << quadGainBits)))
	base := quadMidCode<<8 + int(math.Round(shift*256))
	for k, v := range q[1-ch] {
		if v > 128 && v < 254*256+128 {
			q[1-ch][k] = clampQ88(base + (int(v)-quadMidCode<<8)*g>>quadGainBits)
		}
	}
	shown := core.QBuffer(f.Precision(ch), n)
	idle := core.QBuffer(f.Precision(1-ch), n)
	for k := 0; k+1 < n; k += 2 {
		shown[k], shown[k+1] = min(q[0][k], q[1][k]), max(q[0][k+1], q[1][k+1])
	}
	if n&1 == 1 {
		shown[n-1] = q[ch][n-1]
	}
	dsp.RoundQ8(p[ch], shown)
	for k := range idle {
		idle[k] = quadIdle << 8
		p[1-ch][k] = quadIdle
	}
	f.Traces[ch].Precision, f.Traces[1-ch].Precision = shown, idle
	OrderEnvelopeHead(p[ch], shown)
	OrderEnvelope(p[ch], shown)
	f.Flags.Set(sample.Ordered, true)
}

// keepQuadTrigger falls back from a configured one-channel plan whose
// trigger, programmed after it, reads a channel the plan does not show (a
// plan made without SetWantedTrigger, or from another state): the plan is
// configured again at the two-channel rate, so the record is never
// triggered on the wrong signal, and the next plan sees the trigger.
// TRLC-LINKS: REQ-SDS-293
func (b *Board) keepQuadTrigger() {
	if !quadPlan(b.plan) {
		return
	}
	if r := b.trig.reads; r == quadAnyTrigger || r == b.plan.Request.Channels[0] {
		return
	}
	if err := (*acquirerFacet)(b).Configure(twoChannelPlan(b.plan)); err != nil {
		b.logf("acq: one-channel fallback: %v", err)
	}
}
