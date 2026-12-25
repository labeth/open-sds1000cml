// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"testing"

	"github.com/labeth/open-dso-core/decode"
	core "github.com/labeth/open-dso-core/engine"
)

// restingStream is a digital stream of one-microsecond samples whose line is
// at rest high.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func restingStream() *softStream {
	dec, _ := core.LookupSerialDecoder(core.SerDMX)
	s := &softStream{
		p: SerialParams{Proto: core.SerDMX, Threshold: 128, HaveThr: true}, proto: "dmx512", decoder: dec, mask: 0xff,
		gapFree: true, bits: true, ordStep: 500, sampleS: 1e-6, keepWords: 4, leadWords: 2, pushN: 1 << 18,
	}
	s.dec = decode.NewStreamDecoder(func(_, _ []uint8) decode.Result { return decode.Result{} }, 16, 1<<20)
	s.haveLvl, s.lvl = true, [2]uint16{0xFFFF, 0}
	return s
}

// A line at rest for minutes, hours or days leaves the stream's samples in
// place when it moves again: the words left out are counted past 2^31
// samples, which an int of the device does not hold, and past 2^31 words.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestALineAtRestForDays(t *testing.T) {
	for _, words := range []uint64{1, 100, 1 << 26, 1<<27 - 1, 1<<27 + 100, 1<<28 + 7, 1<<31 + 5, 1<<33 + 1} {
		s := restingStream()
		s.idleWords, s.skipped = s.keepWords, words
		d := testStreams(t.Logf, nil)
		before := s.dec.Next()
		d.feedBitsQuiet(s, []byte{0, 0, 0, 0}) // the line falls
		if got, want := s.dec.Next()+uint64(s.pending()), before+16*(words+1); got != want {
			t.Errorf("%d words at rest: the next sample is %d, want %d", words, got, want)
		}
		if s.skipped != 0 || s.idleWords != 0 {
			t.Errorf("%d words at rest: %d still left out, %d idle", words, s.skipped, s.idleWords)
		}
	}
	// The count of words at rest stops where it has done its work.
	s := restingStream()
	d := testStreams(t.Logf, nil)
	quiet := make([]byte, 4*100)
	for i := range quiet {
		quiet[i] = 0xFF
	}
	s.p.ChA, s.lvl = 0, [2]uint16{0xFFFF, 0}
	d.feedBitsQuiet(s, quiet)
	if s.idleWords != s.keepWords || s.skipped != uint64(100-s.keepWords) || s.pending() != 16*s.keepWords {
		t.Errorf("100 words at rest: %d idle, %d left out, %d samples queued", s.idleWords, s.skipped, s.pending())
	}
}
