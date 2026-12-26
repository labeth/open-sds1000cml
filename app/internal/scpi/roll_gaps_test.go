// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/sample"
)

// PAVA? of a roll with gaps reads the mean and the RMS of every sample shown, as
// the screen does, and no frequency that no stretch between two gaps holds.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-024
func TestPAVAOfARollWithGaps(t *testing.T) {
	h, fs := newH(t)
	const n = 3800
	f := &sample.Frame{Seq: 7, WinPoints: n, TriggerAt: -1, SampleS: 262e-6, Content: sample.RawDecimated, Flags: sample.Roll | sample.Ordered | sample.Precision}
	held := make([]bool, n)
	for ch := range 2 {
		tr := sample.Trace{Ch: ch, Format: sample.CodeFormat{Bits: 8, Storage: sample.U8, Max: 255, Mid: 128}, CodesPerDiv: 25, Valid: n, Codes8: make([]uint8, n), Precision: make([]uint16, n), PrecisionFrac: 8, Held: held, Scale: sample.Scale{Zero: 128, PerCode: .04}}
		for i := range n {
			if held[i] = i%250 >= 190; !held[i] {
				tr.Codes8[i] = 128
				if i%1700 < 850 {
					tr.Codes8[i] = 178
				}
			} else {
				tr.Codes8[i] = tr.Codes8[i-1]
			}
			tr.Precision[i] = uint16(tr.Codes8[i]) << 8
		}
		f.Traces = append(f.Traces, tr)
	}
	high, all := 0, 0
	for i := range n {
		if !held[i] {
			all++
			if f.Traces[0].Codes8[i] == 178 {
				high++
			}
		}
	}
	share := float64(high) / float64(all)
	_ = share
	fs.frame = f
	read := func(p string) (v float64) {
		if _, err := fmt.Sscanf(strings.TrimPrefix(do(t, h, "C1:PAVA? "+p), "C1:PAVA "+p+","), "%eV", &v); err != nil {
			t.Fatal(p, err)
		}
		return v
	}
	vpp := read("PKPK")
	low := read("MIN")
	if mean := read("MEAN"); !(vpp > 0) || math.Abs(mean-low-share*vpp) > 1e-4*vpp {
		t.Errorf("mean %g over %g, %.3f of the samples are %g higher", mean, low, share, vpp)
	}
	if ac := math.Hypot(read("RMS"), 0); math.Abs(ac*ac-read("MEAN")*read("MEAN")-share*(1-share)*vpp*vpp) > 1e-3*vpp*vpp {
		t.Errorf("RMS %g", ac)
	}
	if got := do(t, h, "C1:PAVA? FREQ"); !strings.Contains(got, "****") {
		t.Errorf("the frequency: %q", got)
	}
}
