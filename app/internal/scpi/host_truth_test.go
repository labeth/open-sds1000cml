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

const outOfRange = "Data out of range\n"

// typedScope is a scope whose trigger type the panel sets.
type typedScope struct{ *fakeScope }

// TRLC-LINKS: REQ-SDS-024
func (s typedScope) SetTrigType(t int) { s.stats.TrigType = t }

// TRLC-LINKS: REQ-SDS-024
func (s typedScope) SetSerialMode(m int) { s.stats.SerialMode = m }

// TRSE does what it accepts and says what runs: a type or a hold-off it does
// not set is refused and changes nothing.
// TRLC-LINKS: REQ-SDS-024
func TestTRSESaysWhatRuns(t *testing.T) {
	h, fs := newH(t)
	h.sc = typedScope{fs}
	for _, c := range [][2]string{
		{"TRSE GLIT,SR,C2,HT,P2,HV,1US", outOfRange},
		{"TRSE EDGE,SR,C2,HT,TI,HV,100NS", outOfRange},
		{"TRSE EDGE,SR,C2,HV,1US", outOfRange},
		{"TRSE EDGE", errHeader + "\n"},
		{"TRSE EDGE,HT,OFF", errHeader + "\n"},
		{"TRSE NONSENSE,SR,C2", errHeader + "\n"},
	} {
		if got := do(t, h, c[0]); got != c[1] || fs.stats.TrigSource != 0 {
			t.Errorf("%s: %q, source %d; want %q and the source as it was", c[0], got, fs.stats.TrigSource, c[1])
		}
	}
	for typ, want := range []string{"EDGE,SR,C1,HT,OFF", "GLIT,SR,C1", "SLEW,SR,C1", "TV,SR,C1"} {
		fs.stats.TrigType = typ
		if got := do(t, h, "TRSE?"); got != "TRSE "+want+"\n" {
			t.Errorf("type %d: %q", typ, got)
		}
	}
	fs.stats.SerialMode = 1
	if got := do(t, h, "TRSE?"); got != "TRSE SERIAL,SR,C1\n" {
		t.Errorf("serial: %q", got)
	}
	if got := do(t, h, "TRSE EDGE,SR,C2;TRSE?"); got != "TRSE EDGE,SR,C2,HT,OFF\n" || fs.stats.TrigType != 0 || fs.stats.SerialMode != 0 {
		t.Errorf("edge over a pulse and serial trigger: %q, type %d", got, fs.stats.TrigType)
	}
}

// The count beside AVERAGE counts, and what ACQW cannot do it refuses.
// TRLC-LINKS: REQ-SDS-024
func TestACQWAverageCount(t *testing.T) {
	h, fs := newH(t)
	if got := do(t, h, "ACQW AVERAGE,64;ACQW?;AVGA?"); got != "ACQW AVERAGE\nAVGA 64\n" {
		t.Errorf("got %q", got)
	}
	fs.stats.AcqMode = engine.AcqNormal
	for line, want := range map[string]string{
		"ACQW AVERAGE,0": outOfRange, "ACQW AVERAGE,257": outOfRange, "ACQW AVERAGE,X": outOfRange,
		"ACQW PEAK_DETECT,4": errHeader + "\n", "ACQW PRECISION": outOfRange,
	} {
		if got := do(t, h, line); got != want || fs.stats.AcqMode != engine.AcqNormal || fs.stats.AvgCount != 64 {
			t.Errorf("%s: %q, mode %d, count %d", line, got, fs.stats.AcqMode, fs.stats.AvgCount)
		}
	}
}

// What nothing applies is not echoed: a unit of amperes, a deskew, a probe
// factor under the front end's least.
// TRLC-LINKS: REQ-SDS-024
func TestSettingsNothingAppliesAreRefused(t *testing.T) {
	h, _ := newH(t)
	for _, line := range []string{"C1:UNIT A", "C1:SKEW 10NS", "C2:SKEW INF", "C1:ATTN 0.5"} {
		if got := do(t, h, line); got != outOfRange {
			t.Errorf("%s: %q", line, got)
		}
	}
	if got := do(t, h, "C1:UNIT V;C1:SKEW 0;C1:UNIT?;C1:SKEW?;C1:ATTN?"); got != "C1:UNIT V\nC1:SKEW 0.00E+00s\nC1:ATTN 1\n" {
		t.Errorf("got %q", got)
	}
}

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
