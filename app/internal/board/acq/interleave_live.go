// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"fmt"
	"math"
	"time"
)

// The converter cores' offsets and gains measured from the board's own
// full-rate records. The built-in table is this project's bench unit's: on
// another unit its fingerprint matches no record and nothing is corrected,
// and even on the bench unit the cores' gains differ (by up to 2 % about
// code 128), which an offset table leaves as a code's ripple at a square
// wave's levels. The live estimate keeps the table's frame: a record's
// phase i is core (i + rotation) mod 5, the rotation the fingerprint finds
// against the offsets in use. A unit whose table matches nothing starts
// the frame from a record whose cores stand clearly apart.
//
// A window is two turns (10 samples) in which each core's two samples agree
// within a code: locally flat. There a core's mean less the window's is its
// offset from the cores' mean at the window's level; the level spread over
// the records gives each core's gain.
const (
	// liveScan bounds the samples a record contributes a channel.
	liveScan = 1 << 15
	// liveMinWindows is the flat windows a record needs to count.
	liveMinWindows = 64
	// liveKeep is each record's forgetting factor: the estimate follows
	// drift over tens of records.
	liveKeep = .95
	// liveReady is the weight, in windows, before an estimate is used.
	liveReady = 2048
	// liveMaxOffset bounds a believed core offset, codes.
	liveMaxOffset = 24
	// liveSeedRMS is the RMS of a record's core pattern, codes, that starts
	// a frame on a unit whose table matches nothing.
	liveSeedRMS = 1
	// liveMaxMiss is the RMS difference, codes, beyond which a record's
	// aligned pattern disagrees with a ready estimate and is not counted (a
	// tone at Fs/5 looks like an offset pattern).
	liveMaxMiss = 2
	// liveMinLevelVar is the level spread (variance, codes²) before the
	// gains are fitted; liveMaxSlope bounds a core's gain correction.
	liveMinLevelVar = 16 * 16
	liveMaxSlope    = .05
	// liveJump is the change of a core, in codes, that rebuilds the tables at
	// once; one from liveRetable on, mostly the estimate's own noise, waits
	// until half as many records were counted since the last tables as since
	// the last jump, liveCalm of them at the most.
	liveJump    = .25
	liveRetable = .05
	liveCalm    = 64
	// liveSkip is how many records go by uncounted between two counted ones
	// once the cores have stood still for liveCalm: a drift takes minutes.
	liveSkip = 7
)

// liveEstimator is each channel's running core offsets, each a line in the
// level, in the table's frame: forgetting-weighted sums of the windows'
// core offsets t, levels l, l² and l·t.
type liveEstimator struct {
	n           [2]float64
	tsum, ltsum [2][5]float64
	lsum, l2sum [2]float64
	used        [2][5]float64 // the offsets the tables were built with
	usedSlope   [2][5]float64
	heldSlope   [2][5]float64 // the last gains fitted from levels spread enough
	ready       [2]bool
	seeded      bool // the frame is the records' own, not the table's
	calm        int  // the records counted since a core jumped, liveCalm at most
	tabled      int  // and since the tables were made
	skip        int  // the records to go by uncounted
}

// recordTerms are one channel's flat-window sums in the record's phases.
type recordTerms struct {
	t, lt   [5]int64 // in tenths of a code (t), and tenths·codes·10 (lt)
	l, l2   int64    // in tenths of a code, and their squares
	windows int
}

// windowTerms sums x's flat windows (each core's two samples within a
// code, none clipped, no core further than liveMaxOffset from the mean).
// TRLC-LINKS: REQ-SDS-016
func windowTerms(x []uint8) (r recordTerms) {
windows:
	for k := 0; k+10 <= len(x) && k < liveScan; k += 5 {
		w := x[k : k+10 : k+10]
		total := 0
		for p := range 5 {
			a, c := int(w[p]), int(w[p+5])
			if a-c > 1 || c-a > 1 || a == 0 || a == 255 || c == 0 || c == 255 {
				continue windows
			}
			total += a + c
		}
		var t [5]int
		for p := range 5 {
			t[p] = 5*(int(w[p])+int(w[p+5])) - total // 10(core mean - window mean)
			if t[p] > 10*liveMaxOffset || t[p] < -10*liveMaxOffset {
				continue windows
			}
		}
		for p := range 5 {
			r.t[p] += int64(t[p])
			r.lt[p] += int64(total * t[p])
		}
		r.l += int64(total)
		r.l2 += int64(total * total)
		r.windows++
	}
	return r
}

// pattern is the record's mean core offsets in its own phases, codes.
// TRLC-LINKS: REQ-SDS-016
func (r *recordTerms) pattern() (p [5]float64) {
	for i := range 5 {
		p[i] = float64(r.t[i]) / 10 / float64(r.windows)
	}
	return p
}

// LiveInterleaveCalibration is cal measuring its offsets and gains from the
// records (Observe), its table the frame and the correction until then.
// TRLC-LINKS: REQ-SDS-016
func LiveInterleaveCalibration(cal *InterleaveCalibration) *InterleaveCalibration {
	cal.live = &liveEstimator{}
	return cal
}

// Observe feeds a full-rate two-channel record's raw codes (before any
// correction) to the live estimate; retabled when the offsets in use
// changed. A calibration without a live estimate ignores it. OWNER.
// TRLC-LINKS: REQ-SDS-016
func (c *InterleaveCalibration) Observe(a, b []uint8) (retabled bool) {
	e := c.live
	if e == nil || len(a) < 2000 || len(a) != len(b) {
		return false
	}
	if e.skip > 0 {
		e.skip--
		return false
	}
	terms := [2]recordTerms{windowTerms(a), windowTerms(b)}
	rot, found := c.rotation(a, b)
	if !found {
		if e.ready[0] || e.ready[1] || e.n[0]+e.n[1] > 0 {
			return false
		}
		// nothing measured and the table matches nothing: a record whose
		// cores stand clearly apart starts the frame, the other channel's
		// offsets measured in it from zero
		strong := false
		for ch := range 2 {
			if terms[ch].windows >= liveMinWindows && rms(terms[ch].pattern()) >= liveSeedRMS {
				strong = true
			}
		}
		if !strong {
			return false
		}
		for ch := range 2 {
			c.Offset[ch] = [5]float64{}
			if terms[ch].windows >= liveMinWindows {
				c.Offset[ch] = terms[ch].pattern()
			}
			c.slope[ch] = [5]float64{}
		}
		c.tableReady = false
		e.seeded, rot = true, 0
		retabled = true
	}
	if e.calm, e.tabled = min(e.calm+1, liveCalm), e.tabled+1; e.calm == liveCalm {
		e.skip = liveSkip
	}
	least := liveJump
	if 2*e.tabled >= e.calm {
		least = liveRetable
	}
	for ch := range 2 {
		r := &terms[ch]
		if r.windows < liveMinWindows {
			continue
		}
		if e.ready[ch] {
			p := r.pattern()
			want := c.patternAt(ch, float64(r.l)/10/float64(r.windows))
			miss := 0.0
			for i := range 5 {
				d := p[i] - want[(i+rot)%5]
				miss += d * d / 5
			}
			if math.Sqrt(miss) > liveMaxMiss {
				continue
			}
		}
		n := float64(r.windows)
		e.n[ch] = e.n[ch]*liveKeep + n
		e.lsum[ch] = e.lsum[ch]*liveKeep + float64(r.l)/10
		e.l2sum[ch] = e.l2sum[ch]*liveKeep + float64(r.l2)/100
		for i := range 5 {
			k := (i + rot) % 5
			e.tsum[ch][k] = e.tsum[ch][k]*liveKeep + float64(r.t[i])/10
			e.ltsum[ch][k] = e.ltsum[ch][k]*liveKeep + float64(r.lt[i])/100
		}
		if e.n[ch] < liveReady {
			continue
		}
		off, slope := e.fit(ch)
		if e.spread(ch) {
			e.heldSlope[ch] = slope
		}
		moved := 0.0
		for k := range 5 {
			moved = max(moved, math.Abs(off[k]-e.used[ch][k]), 128*math.Abs(slope[k]-e.usedSlope[ch][k]))
		}
		if !e.ready[ch] || moved > liveJump {
			e.calm, e.skip = 0, 0
		}
		if !e.ready[ch] || moved > least {
			e.tabled = 0
			e.ready[ch], e.used[ch], e.usedSlope[ch] = true, off, slope
			c.Offset[ch], c.slope[ch] = off, slope
			c.tableReady = false
			retabled = true
		}
	}
	return retabled
}

// lookAgain counts the next records, each of them, and follows what they show: the
// converters' range changed, and with it how far the cores stand apart.
// TRLC-LINKS: REQ-SDS-016
func (c *InterleaveCalibration) lookAgain() {
	if c.live != nil {
		c.live.calm, c.live.skip = 0, 0
	}
}

// fit is channel ch's core offsets at code 128 and their slopes. While
// the remembered levels spread too little (a trace held still forgets the
// others in tens of records) the slopes are the last ones fitted from a
// spread, 0 before any: the gains do not drift, and the offsets are still
// fitted at the level the records show.
// TRLC-LINKS: REQ-SDS-016
func (e *liveEstimator) fit(ch int) (off, slope [5]float64) {
	n := e.n[ch]
	ml := e.lsum[ch] / n
	vl := e.l2sum[ch]/n - ml*ml
	slope = e.heldSlope[ch]
	for k := range 5 {
		mt := e.tsum[ch][k] / n
		if vl >= liveMinLevelVar {
			slope[k] = max(-liveMaxSlope, min(liveMaxSlope, (e.ltsum[ch][k]/n-ml*mt)/vl))
		}
		off[k] = mt + slope[k]*(128-ml)
	}
	return off, slope
}

// spread reports whether channel ch's remembered levels spread enough to
// fit the gains.
// TRLC-LINKS: REQ-SDS-016
func (e *liveEstimator) spread(ch int) bool {
	ml := e.lsum[ch] / e.n[ch]
	return e.l2sum[ch]/e.n[ch]-ml*ml >= liveMinLevelVar
}

// rms is p's root mean square.
// TRLC-LINKS: REQ-SDS-016
func rms(p [5]float64) float64 {
	s := 0.0
	for _, v := range p {
		s += v * v / 5
	}
	return math.Sqrt(s)
}

// Live reports whether the calibration measures its offsets from the
// records.
// TRLC-LINKS: REQ-SDS-016
func (c *InterleaveCalibration) Live() bool { return c.live != nil }

// Measured reports whether channel ch's offsets in use are measured live.
// TRLC-LINKS: REQ-SDS-016
func (c *InterleaveCalibration) Measured(ch int) bool {
	return c.live != nil && c.live.ready[ch&1]
}

// CoreSpread is channel ch's offsets in use at code 128 (codes) and the
// cores' gain corrections (fractions), for the log and the status.
// TRLC-LINKS: REQ-SDS-016
func (c *InterleaveCalibration) CoreSpread(ch int) (off, gain [5]float64) {
	return c.Offset[ch&1], c.slope[ch&1]
}

// coresTold is what the log was last told of the cores. The tables follow them
// with every few records; the log gets what is news.
type coresTold struct {
	at  time.Time
	off [2][5]float64
}

const (
	coresNews  = 1.0         // codes a core has moved by since it was last told
	coresEvery = time.Minute // between two lines at the least
)

// due reports news of c's cores at now, and takes them as told.
// TRLC-LINKS: REQ-SDS-016
func (t *coresTold) due(now time.Time, c *InterleaveCalibration) bool {
	if !t.at.IsZero() && now.Sub(t.at) < coresEvery {
		return false
	}
	news := t.at.IsZero()
	var off [2][5]float64
	for ch := range off {
		off[ch], _ = c.CoreSpread(ch)
		for k, v := range off[ch] {
			news = news || math.Abs(v-t.off[ch][k]) >= coresNews
		}
	}
	if news {
		t.at, t.off = now, off
	}
	return news
}

// logCoreSpread logs the live calibration's core offsets and gains as the
// tables now correct them, when they are news.
// TRLC-LINKS: REQ-SDS-016
func (b *Board) logCoreSpread() {
	c := b.cond.cal
	if !b.cond.told.due(b.now(), c) {
		return
	}
	var parts [2]string
	for ch := range 2 {
		off, g := c.CoreSpread(ch)
		lo, hi, glo, ghi := off[0], off[0], g[0], g[0]
		for k := range 5 {
			lo, hi, glo, ghi = min(lo, off[k]), max(hi, off[k]), min(glo, g[k]), max(ghi, g[k])
		}
		parts[ch] = fmt.Sprintf("C%d %.2f codes apart at mid-scale, gains %.2f %% apart", ch+1, hi-lo, 100*(ghi-glo))
	}
	b.logf("acq: converter cores: %s; %s", parts[0], parts[1])
}
