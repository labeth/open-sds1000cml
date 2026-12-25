// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

// unitCores are a unit's five cores' offsets (codes at code 128) and gain
// errors (fractions) a channel.
type unitCores struct {
	off  [2][5]float64
	gain [2][5]float64
}

// record is n samples a channel of a 200-sample square wave between codes
// 80 and 175, read with the cores starting at rotation rot (sample i on
// core (i+rot) mod 5), with Gaussian noise of sigma codes.
func (u unitCores) record(rng *rand.Rand, n, rot int, sigma float64) (a, b []uint8) {
	out := [2][]uint8{make([]uint8, n), make([]uint8, n)}
	for ch := range 2 {
		for i := range n {
			lv := 80.0
			if (i+31*ch)%400 >= 200 {
				lv = 175
			}
			k := (i + rot) % 5
			v := 128 + (lv-128)*(1+u.gain[ch][k]) + u.off[ch][k] + sigma*rng.NormFloat64()
			out[ch][i] = uint8(min(254, max(1, math.Round(v))))
		}
	}
	return out[0], out[1]
}

// coresApart is, on record (a, b)'s corrected Q8.8 words, the largest
// spread of the five phases' means at each level of the square wave.
func coresApart(q [2][]uint16) (worst float64) {
	for ch := range 2 {
		for _, hi := range []bool{false, true} {
			var sum [5]float64
			var n [5]float64
			for i, v := range q[ch] {
				p := (i + 31*ch) % 400
				if p%200 < 10 || p%200 >= 190 || (p >= 200) != hi {
					continue
				}
				sum[i%5] += float64(v) / 256
				n[i%5]++
			}
			lo, top := math.Inf(1), math.Inf(-1)
			for k := range 5 {
				lo, top = min(lo, sum[k]/n[k]), max(top, sum[k]/n[k])
			}
			worst = max(worst, top-lo)
		}
	}
	return worst
}

var benchCores = unitCores{
	off:  [2][5]float64{{-4.5, -4.4, -3, 5.3, 6.6}, {-.1, -2.6, 1.2, .6, .9}},
	gain: [2][5]float64{{.01, -.012, .004, -.008, .006}, {-.006, .004, .008, -.004, -.002}},
}

// run feeds 60 records at random rotations to cal, then corrects one more
// and returns how far apart its cores still are.
func run(t *testing.T, cal *InterleaveCalibration, u unitCores, seed int64) float64 {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	for range 60 {
		a, b := u.record(rng, 16000, rng.Intn(5), .7)
		cal.Observe(a, b)
	}
	a, b := u.record(rng, 16000, rng.Intn(5), .7)
	q1, q2 := make([]uint16, len(a)), make([]uint16, len(a))
	if !cal.Apply(a, b, q1, q2, [2]float64{1, 1}, 2e-9) {
		t.Fatal("the calibration did not apply")
	}
	return coresApart([2][]uint16{q1, q2})
}

// On the unit whose table is built in, the live estimate keeps the table's
// frame and adds the cores' gains: neither of a square wave's levels shows
// the cores apart.
// TRLC-LINKS: REQ-SDS-016
func TestLiveCoresOnTheTableUnit(t *testing.T) {
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		t.Fatal(err)
	}
	table := *cal
	table.live = nil
	if d := run(t, &table, benchCores, 1); d < .5 {
		t.Fatalf("the fixed table alone leaves the cores %.2f codes apart: no gain to correct", d)
	}
	if d := run(t, cal, benchCores, 1); d > .15 {
		t.Errorf("live: cores %.2f codes apart after the correction", d)
	}
	for ch := range 2 {
		if !cal.Measured(ch) {
			t.Errorf("C%d not measured", ch+1)
		}
	}
}

// Another unit's cores match nothing in the built-in table: the estimate
// starts its own frame from a record and corrects them all the same.
// TRLC-LINKS: REQ-SDS-016
func TestLiveCoresOnAnotherUnit(t *testing.T) {
	other := unitCores{
		off:  [2][5]float64{{2.1, -3.4, .9, 3.2, -2.8}, {1.5, 1.1, -2.9, -1.2, 1.5}},
		gain: [2][5]float64{{-.01, .01, .005, -.002, -.003}, {.008, -.004, -.004, .002, -.002}},
	}
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		t.Fatal(err)
	}
	if d := run(t, cal, other, 2); d > .15 {
		t.Errorf("cores %.2f codes apart after the correction", d)
	}
	if !cal.live.seeded {
		t.Error("the frame was not started from the records")
	}
}

// A record without flat stretches (a fast signal) neither seeds a frame
// nor moves the estimate.
// TRLC-LINKS: REQ-SDS-016
func TestLiveCoresIgnoreFastSignals(t *testing.T) {
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		t.Fatal(err)
	}
	cal.Offset = [2][5]float64{} // a table that matches nothing
	rng := rand.New(rand.NewSource(3))
	for range 20 {
		a, b := make([]uint8, 16000), make([]uint8, 16000)
		for i := range a {
			a[i] = uint8(128 + 100*math.Sin(float64(i)*.37) + rng.NormFloat64())
			b[i] = uint8(128 + 90*math.Sin(float64(i)*.41+1) + rng.NormFloat64())
		}
		if cal.Observe(a, b) {
			t.Fatal("a fast signal changed the offsets")
		}
	}
	if cal.live.seeded || cal.live.n != [2]float64{} {
		t.Errorf("a fast signal fed the estimate: seeded %v, weight %v", cal.live.seeded, cal.live.n)
	}
}

// A DC level far from mid-scale shows the cores' gain differences on top
// of their offsets (about a code at code 240 here): once measured, such a
// record still finds its rotation and is corrected, at every rotation.
// (Matching it against the mid-scale offsets alone found none, and the
// record went out uncorrected: the bench's 3.3 V on 1 V/div, at the edge
// of that match, showed the cores 11 codes apart.)
// TRLC-LINKS: REQ-SDS-016
func TestLiveCoresFarFromMidScale(t *testing.T) {
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		t.Fatal(err)
	}
	// both channels' cores about 1.2 % apart in gain, as on the bench unit
	// (with one channel matching, its rotation would carry the other)
	u := unitCores{off: benchCores.off, gain: [2][5]float64{{.012, -.012, .005, -.008, .003}, {-.012, .011, .007, -.008, .002}}}
	run(t, cal, u, 3)
	rng := rand.New(rand.NewSource(4))
	for _, lv := range []float64{240, 16} {
		for rot := range 5 {
			var x [2][]uint8
			for ch := range 2 {
				x[ch] = make([]uint8, 16000)
				for i := range x[ch] {
					k := (i + rot) % 5
					v := 128 + (lv-128)*(1+u.gain[ch][k]) + u.off[ch][k] + .3*rng.NormFloat64()
					x[ch][i] = uint8(math.Round(v))
				}
			}
			q1, q2 := make([]uint16, 16000), make([]uint16, 16000)
			if !cal.Apply(x[0], x[1], q1, q2, [2]float64{1, 1}, 2e-9) {
				t.Fatalf("level %g, rotation %d: not corrected", lv, rot)
			}
			for ch, q := range [][]uint16{q1, q2} {
				var sum [5]float64
				for i, v := range q {
					sum[i%5] += float64(v) / 256
				}
				lo, hi := math.Inf(1), math.Inf(-1)
				for k := range 5 {
					lo, hi = min(lo, sum[k]/3200), max(hi, sum[k]/3200)
				}
				if hi-lo > .3 {
					t.Errorf("level %g, rotation %d: C%d cores %.2f codes apart", lv, rot, ch+1, hi-lo)
				}
			}
		}
	}
}

// dcRecord is n samples a channel of DC level lv on unit u's cores at
// rotation rot, with Gaussian noise of sigma codes.
func (u unitCores) dcRecord(rng *rand.Rand, n, rot int, lv, sigma float64) (a, b []uint8) {
	var x [2][]uint8
	for ch := range 2 {
		x[ch] = make([]uint8, n)
		for i := range x[ch] {
			k := (i + rot) % 5
			v := 128 + (lv-128)*(1+u.gain[ch][k]) + u.off[ch][k] + sigma*rng.NormFloat64()
			x[ch][i] = uint8(min(254, max(1, math.Round(v))))
		}
	}
	return x[0], x[1]
}

// phasesApart is the largest spread, codes, of the five phases' means of
// a corrected DC record, over both channels.
func phasesApart(q [2][]uint16) (worst float64) {
	for _, c := range q {
		var sum [5]float64
		for i, v := range c {
			sum[i%5] += float64(v) / 256
		}
		lo, hi := math.Inf(1), math.Inf(-1)
		for k := range 5 {
			lo, hi = min(lo, sum[k]), max(hi, sum[k])
		}
		worst = max(worst, (hi-lo)/float64(len(c)/5))
	}
	return worst
}

// A DC level held for tens of records (the zero calibration's readings at
// -3 divisions) and then a jump to the other side of the screen (+3
// divisions): the estimate holds the cores' gains through the still level
// and follows the jump, rather than missing every record at the new level
// and leaving them uncorrected (the bench's zero calibration stopped at
// 5 V/div, C1's cores 11 codes apart, four records running).
// TRLC-LINKS: REQ-SDS-016
func TestLiveCoresAfterAStillLevel(t *testing.T) {
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		t.Fatal(err)
	}
	u := unitCores{off: benchCores.off, gain: [2][5]float64{{.012, -.012, .005, -.008, .003}, {-.012, .011, .007, -.008, .002}}}
	run(t, cal, u, 5)
	rng := rand.New(rand.NewSource(6))
	for _, step := range []struct {
		lv      float64
		records int
	}{{128, 48}, {53, 48}, {203, 48}, {128, 48}, {53, 48}, {203, 48}} {
		var worst float64
		for r := range step.records {
			a, b := u.dcRecord(rng, 16000, rng.Intn(5), step.lv+rng.Float64()*2-1, .4)
			cal.Observe(a, b)
			q1, q2 := make([]uint16, len(a)), make([]uint16, len(a))
			if !cal.Apply(a, b, q1, q2, [2]float64{1, 1}, 2e-9) {
				if r >= 8 {
					t.Fatalf("level %g, record %d: not corrected", step.lv, r)
				}
				continue
			}
			if r >= 8 {
				worst = max(worst, phasesApart([2][]uint16{q1, q2}))
			}
		}
		if worst > .5 {
			t.Errorf("level %g: cores up to %.2f codes apart after its first 8 records", step.lv, worst)
		}
	}
}

// A gain fit gone wrong (here 1.5 % per core off, about 1.1 codes at
// three divisions from mid-scale) misses a far level's pattern by more
// than the strict match takes: the rotation that still stands clearly
// apart from the others is used, the record is corrected, and the fit
// relearns there instead of locking that level out.
// TRLC-LINKS: REQ-SDS-016
func TestLiveCoresRecoverAWrongGainFit(t *testing.T) {
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		t.Fatal(err)
	}
	u := unitCores{off: benchCores.off, gain: [2][5]float64{{.012, -.012, .005, -.008, .003}, {-.012, .011, .007, -.008, .002}}}
	run(t, cal, u, 7)
	wrong := [5]float64{.015, -.015, .015, -.015, 0}
	for ch := range 2 {
		for k := range 5 {
			cal.slope[ch][k] += wrong[k]
		}
		cal.live.usedSlope[ch] = cal.slope[ch]
	}
	cal.tableReady = false
	rng := rand.New(rand.NewSource(8))
	var worst float64
	for r := range 40 {
		a, b := u.dcRecord(rng, 16000, rng.Intn(5), 203+rng.Float64()*2-1, .4)
		cal.Observe(a, b)
		q1, q2 := make([]uint16, len(a)), make([]uint16, len(a))
		if !cal.Apply(a, b, q1, q2, [2]float64{1, 1}, 2e-9) {
			t.Fatalf("record %d at level 203: not corrected", r)
		}
		if r >= 20 {
			worst = max(worst, phasesApart([2][]uint16{q1, q2}))
		}
	}
	if worst > .5 {
		t.Errorf("cores up to %.2f codes apart after 20 records", worst)
	}
}

// A trace held on one level long enough to forget the others keeps the
// cores' gains fitted before (they fell to 0, and the live log showed
// "gains 0.00 % apart" after a still trace).
// TRLC-LINKS: REQ-SDS-016
func TestLiveGainsHeldOnAStillLevel(t *testing.T) {
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		t.Fatal(err)
	}
	u := unitCores{off: benchCores.off, gain: [2][5]float64{{.012, -.012, .005, -.008, .003}, {-.012, .011, .007, -.008, .002}}}
	run(t, cal, u, 9)
	_, before := cal.CoreSpread(0)
	rng := rand.New(rand.NewSource(10))
	for range 300 {
		a, b := u.dcRecord(rng, 16000, rng.Intn(5), 60, .4)
		cal.Observe(a, b)
	}
	_, after := cal.CoreSpread(0)
	for k := range 5 {
		if math.Abs(after[k]-before[k]) > .002 || after[k] == 0 {
			t.Errorf("core %d: gain %.4f after a still level, %.4f before", k, after[k], before[k])
		}
	}
}

// The tables follow the cores with every few records; the log is told once a
// minute at the most, and only of a core that moved by a code.
// TRLC-LINKS: REQ-SDS-016
func TestTheLogIsToldOfTheCoresOnlyWhenTheyMove(t *testing.T) {
	now, lines := time.Unix(1000, 0), 0
	b := New(Config{})
	b.SetLog(func(string, ...any) { lines++ }, func() time.Time { return now })
	cal := &InterleaveCalibration{}
	b.cond.cal = cal
	for i := range 10_000 { // two hours of retables that tell nothing new
		now = now.Add(700 * time.Millisecond)
		cal.Offset[0][1] = .1 * float64(i%5)
		b.logCoreSpread()
	}
	if lines != 1 {
		t.Errorf("%d lines for cores that stand still", lines)
	}
	for i := range 1000 { // and ten minutes of cores that jump about
		now = now.Add(600 * time.Millisecond)
		cal.Offset[1][2] = float64(5 * (i % 2))
		b.logCoreSpread()
	}
	if lines < 3 || lines > 12 {
		t.Errorf("%d lines in ten minutes", lines)
	}
}
