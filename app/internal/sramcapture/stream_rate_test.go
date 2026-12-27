// ENGMODEL-OWNER-UNIT: FU-APP-SRAMCAPTURE

package sramcapture

import (
	"math"
	"testing"
)

// rateFake is a stream image with the registers of regs.
type rateFake struct {
	*streamFake
	regs map[uint16]uint16
}

// TRLC-LINKS: REQ-SDS-035
func (f *rateFake) Read(p uint8, r uint16) (uint16, error) {
	if v, ok := f.regs[r]; ok {
		return v, nil
	}
	return f.streamFake.Read(p, r)
}

// The stream's word rate is the one the image runs at: the decimation's, a peak
// bucket's or sixteen digital periods' pace, or a paced ramp's.
// TRLC-LINKS: REQ-SDS-035
func TestStreamWordRate(t *testing.T) {
	for _, c := range []struct {
		name                     string
		log, ring, lo, hi, ramps uint16
		want                     float64
	}{
		{"2^8", 8, 0, 0, 0, 0, 1953125},
		{"2^20", 20, 0, 0, 0, 0, 476.837},
		{"a bucket of 100 words", 8, 0, 100, 0, 0, 2.5e6},
		{"a bucket of 2^19 words", 8, 0, 0, 8, 0, 476.837},
		{"a digital period of 7 words", 9, streamRingCapability, 7, 0, 0, 250e6 / 112},
		{"a ramp a word each 125 clocks", 9, 0, 0, 0, 125, 2e6},
	} {
		f := frozenBus()
		f.revision = 11
		m := &rateFake{streamFake: &streamFake{fakeBus: f}, regs: map[uint16]uint16{
			28: c.log, 61: c.ring, 65: streamPaceCapability, 66: c.lo, 67: c.hi, 68: c.ramps,
		}}
		s, err := New(m)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.StreamWordRate(); err != nil || math.Abs(got-c.want) > c.want*1e-5 {
			t.Errorf("%s: %.1f words/s, %v; want %.1f", c.name, got, err, c.want)
		}
	}
}
