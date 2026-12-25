// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"math"
	"math/rand"
	"testing"
)

// bus is a record of a line idling at code 175 with short stretches at code
// 80 that differ from record to record, as a bus is: its levels' spread, and
// with it the gains' fit, moves with every record.
func (u unitCores) bus(rng *rand.Rand, n int) (a, b []uint8) {
	out := [2][]uint8{make([]uint8, n), make([]uint8, n)}
	low, at := rng.Intn(n/8), rng.Intn(n)
	rot := rng.Intn(5)
	for ch := range 2 {
		for i := range n {
			lv := 175.0
			if d := (i - at + n) % n; d < low && d%400 < 200 {
				lv = 80
			}
			k := (i + rot) % 5
			v := 128 + (lv-128)*(1+u.gain[ch][k]) + u.off[ch][k] + .7*rng.NormFloat64()
			out[ch][i] = uint8(min(254, max(1, math.Round(v))))
		}
	}
	return out[0], out[1]
}

// Cores that stand still keep their tables, whatever the signal; ones that
// drift are followed, and one that jumps is corrected at once.
// TRLC-LINKS: REQ-SDS-016
func TestSteadyCoresKeepTheirTables(t *testing.T) {
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		t.Fatal(err)
	}
	u := benchCores
	rng := rand.New(rand.NewSource(5))
	made, worst := 0, 0.0
	feed := func(records int, each func()) {
		made, worst = 0, 0
		for i := range records {
			each()
			a, b := u.bus(rng, 8000)
			if cal.Observe(a, b) {
				made++
			}
			if i > records/2 {
				for ch := range 2 {
					avg := 0.0
					for k := range 5 {
						avg += u.off[ch][k] / 5
					}
					p := cal.patternAt(ch, 128)
					for k := range 5 {
						worst = max(worst, math.Abs(p[k]-u.off[ch][k]+avg))
					}
				}
			}
		}
	}
	still := func() {}
	feed(200, still)
	feed(1000, still)
	if made > 20 || worst > .3 {
		t.Errorf("standing still: %d tables of 1000 records, %.2f codes off", made, worst)
	}
	feed(1000, func() { u.off[0][3] += 1.0 / 1000 }) // a warming unit: a code in some minutes
	if made > 25 || worst > .4 {
		t.Errorf("drifting: %d tables, %.2f codes off", made, worst)
	}
	u.off[1][2]++
	feed(400, still) // some seconds
	if worst > .3 {
		t.Errorf("after a jump: %.2f codes off", worst)
	}
}

// The tables are the correction's line to the last bit but one, held within a
// word at both ends, whatever the offset and the gain.
// TRLC-LINKS: REQ-SDS-016
func TestCoreTablesAreTheCorrection(t *testing.T) {
	rng := rand.New(rand.NewSource(6))
	for range 500 {
		zero, step := 60*rng.Float64()-30, .8+.4*rng.Float64()
		var got [256]uint16
		coreTable(&got, zero, step)
		for v, w := range got {
			want := min(max(math.Round((zero+step*float64(v))*256), 0), math.MaxUint16)
			if math.Abs(float64(w)-want) > 1 {
				t.Fatalf("code %d at %g + %g v: %d, want %g", v, zero, step, w, want)
			}
		}
	}
}

// BenchmarkCoreObserve is what the measurement costs a record.
// TRLC-LINKS: REQ-SDS-016
func BenchmarkCoreObserve(b *testing.B) {
	cal, err := DefaultInterleaveCalibration()
	if err != nil {
		b.Fatal(err)
	}
	x, y := benchCores.record(rand.New(rand.NewSource(1)), 65536, 2, .7)
	for b.Loop() {
		cal.Observe(x, y)
	}
}

// A V/div change ends the rest between the records that are counted: the first
// record of the new range is; the same V/div again ends nothing.
// TRLC-LINKS: REQ-SDS-016
func TestANewRangeIsLookedAtAtOnce(t *testing.T) {
	cal := LiveInterleaveCalibration(&InterleaveCalibration{})
	b, _, _ := newTestBoard()
	b.cond.cal = cal
	b.SetRecordScale([2]float64{1, 1})
	cal.live.calm, cal.live.skip = liveCalm, liveSkip
	if b.SetRecordScale([2]float64{1, 1}); cal.live.skip != liveSkip {
		t.Error("the same range ended the rest")
	}
	if b.SetRecordScale([2]float64{1, .1}); cal.live.skip != 0 || cal.live.calm != 0 {
		t.Errorf("%d records of the new range go by uncounted", cal.live.skip)
	}
}
