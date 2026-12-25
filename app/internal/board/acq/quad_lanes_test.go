// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// lanesApart is the one-channel record's calibration and merge with each
// converter path in arrays of its own, as it was worked out until the merge
// took the frame's own words: what quadLanes and quadMerge are held to.
func lanesApart(c *InterleaveCalibration, ch int, x []uint8, scale float64, est quadEstimator) (lanes, out []uint16, ok bool) {
	half := len(x) / 2
	e, o := make([]uint8, half), make([]uint8, half)
	qe, qo := make([]uint16, half), make([]uint16, half)
	for k := range half {
		e[k], o[k] = x[2*k], x[2*k+1]
	}
	lanes, out = make([]uint16, len(x)), make([]uint16, len(x))
	for k, v := range x {
		lanes[k] = uint16(v) << 8
	}
	if ok = c.Apply(e, o, qe, qo, [2]float64{scale, scale}, fullRateS); ok {
		for k := range half {
			lanes[2*k], lanes[2*k+1] = qe[k], qo[k]
		}
	}
	quadMerge(ch, lanes, out, est.gain(), est.delta, est.ready, func() {})
	return lanes, out, ok
}

// laneRecord is n merged codes of a sine under c's converter offsets from
// rotation rot on; rails: driven past both ends.
func laneRecord(c *InterleaveCalibration, rng *rand.Rand, n, rot int, rails bool) []uint8 {
	x := make([]uint8, n)
	amp := 60.0
	if rails {
		amp = 160
	}
	for i := range x {
		path, k := i&1, i/2
		v := 128 + amp*math.Sin(float64(i)*.0137) + c.Offset[path][(k+rot)%5] + rng.Float64()
		x[i] = uint8(min(max(math.Round(v), 0), 255))
	}
	return x
}

// The one-channel record's calibration and merge in the frame's own words are
// the ones worked out in arrays of their own, word for word.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func TestTheMergeInPlaceIsTheSame(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 1))
	fits, plain := map[[2]bool]int{}, 0 // calibrated ones by channel 2 and timed; the others
	for i, n := range []int{3999, 4000, 4001, 4007, 4019, 10_000, 65_537, 200_003} {
		for ch := range 2 {
			for _, timed := range []bool{false, true} {
				for _, rails := range []bool{false, true} {
					cal, err := parseInterleaveCalibration(defaultInterleave)
					if err != nil {
						t.Fatal(err)
					}
					scale := 1.0
					if timed { // the scale the gains and the timing were measured at
						for p := range 2 {
							cal.GainVdiv[p], cal.TimingVdiv[p] = scale, scale
							for k := range 5 {
								cal.Gain[p][k] = 1 + .004*float64(k-2)
								cal.TimingNs[p][k] = .05 * float64(k-2)
							}
						}
					}
					x := laneRecord(cal, rng, n, i%5, rails)
					was := slices.Clone(x)
					est := quadEstimator{ch: ch, scale: scale, ratio: 1.013, ratioKnown: true, delta: .8, ready: i%2 == 0}
					lanes, merged, ok := lanesApart(cal, ch, x, scale, est)
					b := New(Config{})
					b.SetInterleaveCalibration(cal)
					b.cond.scale = [2]float64{scale, scale}
					q := make([]uint16, n)
					name := fmt.Sprintf("%d samples, channel %d, timed %v, rails %v", n, ch, timed, rails)
					if got := b.quadLanes(ch, x, q); got != ok {
						t.Fatalf("%s: calibrated %v, was %v", name, got, ok)
					}
					if ok {
						fits[[2]bool{ch == 1, timed}]++
					} else {
						plain++
					}
					if !slices.Equal(q, lanes) || !slices.Equal(x, was) {
						t.Fatalf("%s: the calibrated words differ, or the codes changed", name)
					}
					quadMerge(ch, q, q, est.gain(), est.delta, est.ready, func() {})
					if !slices.Equal(q, merged) {
						t.Fatalf("%s: the merged words differ", name)
					}
				}
			}
		}
	}
	if len(fits) != 4 || plain == 0 {
		t.Errorf("calibrated by channel 2 and timed: %v, not calibrated: %d; want some of each", fits, plain)
	}
}

// The whole one-channel record's calibration and merge.
// TRLC-LINKS: REQ-SDS-016, REQ-SDS-293
func BenchmarkMergeRecord(b *testing.B) {
	cal, err := parseInterleaveCalibration(defaultInterleave)
	if err != nil {
		b.Fatal(err)
	}
	x := laneRecord(cal, rand.New(rand.NewPCG(1, 1)), 1<<21, 2, false)
	board := New(Config{})
	board.SetInterleaveCalibration(cal)
	board.cond.scale = [2]float64{1, 1}
	q := make([]uint16, len(x))
	b.Run("apart", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			lanesApart(cal, 0, x, 1, quadEstimator{})
		}
	})
	b.Run("in place", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			board.quadLanes(0, x, q)
			quadMerge(0, q, q, 1, 0, false, func() {})
		}
	})
}
