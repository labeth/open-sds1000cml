// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/measure"
	"github.com/labeth/open-dso-core/sample"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// square is a 0/200-code square of the given period starting high at phase.
// TRLC-LINKS: REQ-SDS-024
func square(n, period, phase int) []uint8 {
	c := make([]uint8, n)
	for i := range c {
		c[i] = 28
		if ((i + period - phase) % period) < period/2 {
			c[i] = 228
		}
	}
	return c
}

// TRLC-LINKS: REQ-SDS-024
func replyValue(t *testing.T, out string) float64 {
	t.Helper()
	f := strings.Split(strings.TrimSpace(out), ",")
	v, err := strconv.ParseFloat(strings.TrimRight(f[len(f)-1], "SV"), 64)
	if err != nil {
		t.Fatalf("reply %q: %v", out, err)
	}
	return v
}

// C1-C2:MEAD? measures edge delays between the channels (spec 11 lists the
// verb; it must not answer "Undefined header").
// TRLC-LINKS: REQ-SDS-024
func TestMEADDelays(t *testing.T) {
	h, fs := newH(t)
	const n, per, lag = 1000, 100, 10
	fs.frame = &sample.Frame{SampleS: 1e-9, TriggerAt: 500, WinPoints: 500, Traces: []sample.Trace{{Codes8: square(n, per, 5), Valid: n}, {Ch: 1, Codes8: square(n, per, 5+lag), Valid: n}}}
	for _, tc := range []struct {
		arg  string
		want float64
	}{{"FRR", lag * 1e-9}, {"FFF", lag * 1e-9}, {"LRR", lag * 1e-9}, {"FRF", (lag + per/2) * 1e-9}, {"SKEW", lag * 1e-9}, {"PHA", 36}} {
		out := do(t, h, "C1-C2:MEAD? "+tc.arg)
		if !strings.HasPrefix(out, "C1-C2:MEAD "+tc.arg+",") {
			t.Fatalf("%s: %q", tc.arg, out)
		}
		if got := replyValue(t, out); got < tc.want*0.97-1e-12 || got > tc.want*1.03+1e-12 {
			t.Errorf("%s = %g want %g (%q)", tc.arg, got, tc.want, out)
		}
	}
	if got := replyValue(t, do(t, h, "C2-C1:MEAD? FRR")); got > 0 {
		t.Errorf("C2-C1 FRR = %g, want the reverse (negative or the next edge)", got)
	}
	for c, want := range map[string]string{"C1-C2:MEAD? BOGUS": errHeader, "C1-C3:MEAD? FRR": errSuffix, "C1-C1:MEAD? FRR": errSuffix, "C1-C2:PAVA? PKPK": errUndefined} {
		if out := do(t, h, c); out != want+"\n" {
			t.Errorf("%s: %q want %q", c, out, want)
		}
	}
	fs.frame = &sample.Frame{SampleS: 1e-9, Traces: []sample.Trace{{Codes8: make([]uint8, n), Valid: n}, {Ch: 1, Codes8: square(n, per, 5), Valid: n}}}
	if out := do(t, h, "C1-C2:MEAD? FRR"); out != "C1-C2:MEAD FRR,****\n" {
		t.Errorf("flat source: %q", out)
	}
}

type fakeCursors struct {
	fakeDisplay
	on  bool
	typ int
	x   [2]float64
	y   [2]float64
}

// TRLC-LINKS: REQ-SDS-024
func (d *fakeCursors) CursorState() (bool, int, [2]float64, [2]float64) { return d.on, d.typ, d.x, d.y }

// Cn:CRVA? reads the panel cursors in the LCD readout's mapping.
// TRLC-LINKS: REQ-SDS-024
func TestCRVACursorValues(t *testing.T) {
	h, fs := newH(t)
	d := &fakeCursors{}
	h.disp = d
	fs.stats = engine.Stats{TdivS: 1e-6, TrigPosFrac: .5}
	c := make([]uint8, 1000)
	for i := range c {
		c[i] = uint8(128 + i/10) // a ramp: code 128 at sample 0
	}
	fs.frame = &sample.Frame{SampleS: 1e-9, TriggerAt: 500, WinPoints: 1000, Traces: []sample.Trace{{Codes8: c, Valid: 1000}, {Ch: 1, Codes8: c, Valid: 1000}}}
	if out := do(t, h, "C1:CRVA? HREL"); out != "C1:CRVA OFF\n" {
		t.Fatalf("cursors off: %q", out)
	}
	d.on, d.x, d.y = true, [2]float64{0.25, 0.75}, [2]float64{0.25, 0.75}
	out := do(t, h, "C1:CRVA? HREL")
	// dt = 0.5 of 10 us; cursors at samples 250 and 750 -> codes 153, 203 at 1 V/div (25 codes/div)
	want := fmt.Sprintf("C1:CRVA HREL,%s,%s,%s,%s\n", sciS(5e-6), "2.00E+05Hz", sciV(1.0), sciV(3.0))
	if out != want {
		t.Fatalf("HREL %q want %q", out, want)
	}
	// VREL: y 0.25 -> +2 div, 0.75 -> -2 div at 1 V/div: dV = -4 V
	if out := do(t, h, "C1:CRVA? VREL"); out != fmt.Sprintf("C1:CRVA VREL,%s,%s,%s\n", sciV(-4), sciV(2), sciV(-2)) {
		t.Fatalf("VREL %q", out)
	}
	// drawn upside down, the volts are those shown: the upper cursor reads the higher
	do(t, h, "C1:INVS ON")
	if out := do(t, h, "C1:CRVA? VREL"); out != fmt.Sprintf("C1:CRVA VREL,%s,%s,%s\n", sciV(-4), sciV(2), sciV(-2)) {
		t.Errorf("inverted, VREL %q", out)
	}
	if out := do(t, h, "C1:CRVA? HREL"); out != fmt.Sprintf("C1:CRVA HREL,%s,%s,%s,%s\n", sciS(5e-6), "2.00E+05Hz", sciV(-1.0), sciV(-3.0)) {
		t.Errorf("inverted, HREL %q", out)
	}
	do(t, h, "C1:INVS OFF;C1:CPL A1M")
	if out := do(t, h, "C1:CRVA? HREL"); !strings.HasSuffix(out, sciV(-1.0)+","+sciV(1.0)+"\n") {
		t.Errorf("AC, HREL %q: the ramp's middle is 0 V", out)
	}
	do(t, h, "C1:CPL D1M")
	if out := do(t, h, "C1:CRVA? XREL"); out != errHeader+"\n" {
		t.Fatalf("bad mode: %q", out)
	}
}

// An envelope of a signal faster than its buckets holds no mean or RMS:
// PAVA? MEAN and RMS answer **** rather than its (min, max) pairs' midpoint.
// TRLC-LINKS: REQ-SDS-024
func TestPAVAMeanUnknownOnAliasedEnvelope(t *testing.T) {
	r := &measure.Result{Vmean: 1.6, Vrms: 2.3, Vpp: 3.3, EnvAliased: true}
	for _, p := range []string{"MEAN", "RMS"} {
		if v := pavaValue(p, r); !strings.Contains(v, "****") {
			t.Errorf("%s on an aliased envelope: %q", p, v)
		}
	}
	if v := pavaValue("PKPK", r); strings.Contains(v, "****") {
		t.Errorf("PKPK hidden: %q", v)
	}
}

// A clipped channel's middle is not the signal's: no delay is told from it.
// TRLC-LINKS: REQ-SDS-024
func TestMEADOfAClippedChannel(t *testing.T) {
	h, fs := newH(t)
	const n = 1000
	cut := square(n, 100, 15)
	for i, c := range cut {
		if c > 128 {
			cut[i] = 255
		}
	}
	fs.frame = &sample.Frame{SampleS: 1e-9, TriggerAt: 500, WinPoints: 500, Traces: []sample.Trace{{Codes8: square(n, 100, 5), Valid: n}, {Ch: 1, Codes8: cut, Valid: n}}}
	if got := do(t, h, "C1-C2:MEAD? FRR"); got != "C1-C2:MEAD FRR,****\n" {
		t.Errorf("%q", got)
	}
}
