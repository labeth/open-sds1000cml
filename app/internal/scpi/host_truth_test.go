// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/sample"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// On an inverted channel the cursors read what PAVA? and the screen do; the
// transferred record keeps the acquired codes.
// TRLC-LINKS: REQ-SDS-024
func TestCursorsOfAnInvertedChannel(t *testing.T) {
	h, fs := newH(t)
	h.disp = &fakeCursors{on: true, x: [2]float64{.25, .75}, y: [2]float64{.25, .75}}
	fs.stats = engine.Stats{TdivS: 1e-6, TrigPosFrac: .5}
	c := slices.Concat(slices.Repeat([]uint8{128}, 500), slices.Repeat([]uint8{203}, 500)) // 0 V and 3 V
	fs.frame = &sample.Frame{SampleS: 1e-9, TriggerAt: 500, WinPoints: 1000, Traces: []sample.Trace{{Codes8: c, Valid: 1000}, {Ch: 1, Codes8: c, Valid: 1000}}}
	volts := func() (at [2]float64, low float64) {
		f := strings.Split(strings.TrimSpace(do(t, h, "C1:CRVA? HREL")), ",")
		if len(f) != 5 {
			t.Fatalf("CRVA? answered %q", f)
		}
		for k := range at {
			_, _ = fmt.Sscanf(f[3+k], "%eV", &at[k])
		}
		_, _ = fmt.Sscanf(strings.TrimPrefix(do(t, h, "C1:PAVA? MIN"), "C1:PAVA MIN,"), "%eV", &low)
		return at, low
	}
	wave := do(t, h, "C1:WF? DAT2")
	if at, _ := volts(); at != [2]float64{0, 3} {
		t.Fatalf("upright the cursors read %v", at)
	}
	h.SetInverted(0, true)
	if at, low := volts(); at[0] != 0 || at[1] != -3 || low > -2.9 {
		t.Errorf("inverted the cursors read %v V beside a minimum of %g V, want 0 and -3", at, low)
	}
	if do(t, h, "C1:WF? DAT2") != wave {
		t.Error("the transferred codes turned over with the display")
	}
}
