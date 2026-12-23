// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"slices"
	"testing"

	"github.com/labeth/open-dso-core/webserver/wire"
)

// A frame with precision words serves them whole, their fraction bits in the
// trace's format.
// TRLC-LINKS: REQ-SDS-163
func TestPrecisionBinaryPayload(t *testing.T) {
	var f wire.Frame
	f.FromReply(wire.FrameReply{Seq: 1, Cols: 2, Depth: 2, C1: []int16{100, 255}, C2: []int16{101, 0}, Q1: []uint16{25601, 65535}, Q2: []uint16{25728, 0}, FractionBits: 8})
	b, err := wire.EncodeFrame2(&f)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wire.DecodeFrame2(b)
	if err != nil {
		t.Fatal(err)
	}
	for ch, want := range [][]uint16{{25601, 65535}, {25728, 0}} {
		if tr := got.Traces[ch]; tr.Fmt.Frac != 8 || !slices.Equal(tr.Codes.U16, want) {
			t.Fatalf("C%d: frac %d words %v, want %v", ch+1, tr.Fmt.Frac, tr.Codes.U16, want)
		}
	}
}
