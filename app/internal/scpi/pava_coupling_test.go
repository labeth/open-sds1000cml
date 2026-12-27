// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"math"
	"testing"

	"github.com/labeth/open-dso-core/sample"
)

// Cn:PAVA? answers what the screen shows under AC and GND coupling, of a frame
// without precision words as of one with them.
// TRLC-LINKS: REQ-SDS-021, REQ-SDS-024
func TestPAVACoupledWithoutPrecisionWords(t *testing.T) {
	const n = 4000
	codes, words := square(n, 200, 0), make([]uint16, n) // 8 V at 1 V/div, about -0.8 V
	for i := range codes {
		codes[i] -= 20
		words[i] = uint16(codes[i]) << 8
	}
	for name, q := range map[string][]uint16{"with words": words, "without": nil} {
		h, fs := newH(t)
		fs.frame = &sample.Frame{SampleS: 1e-6, WinPoints: n, Traces: []sample.Trace{{Codes8: codes, Precision: q, Valid: n}, {Ch: 1, Codes8: codes, Precision: q, Valid: n}}}
		for _, tc := range []struct {
			cpl, arg string
			want     float64
		}{
			{"A1M", "MAX", 4},
			{"A1M", "MIN", -4},
			{"A1M", "TOP", 4},
			{"A1M", "BASE", -4},
			{"A1M", "MEAN", 0},
			{"A1M", "RMS", 4},
			{"GND", "PKPK", 0},
			{"GND", "MAX", 0},
			{"D1M", "PKPK", 8},
		} {
			do(t, h, "C1:CPL "+tc.cpl)
			if got := replyValue(t, do(t, h, "C1:PAVA? "+tc.arg)); math.Abs(got-tc.want) > 1e-6 {
				t.Errorf("%s, %s: %s %g V, want %g", name, tc.cpl, tc.arg, got, tc.want)
			}
		}
	}
}
