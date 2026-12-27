// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/measure"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/uimodel"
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

// fakeCursors is a panel whose cursors read r.
type fakeCursors struct {
	fakeDisplay
	r uimodel.CursorReadout
}

// TRLC-LINKS: REQ-SDS-024
func (d *fakeCursors) CursorReadout(int) uimodel.CursorReadout { return d.r }

// Cn:CRVA? answers the panel's own reading of its cursors.
// TRLC-LINKS: REQ-SDS-024
func TestCRVACursorValues(t *testing.T) {
	h, _ := newH(t)
	d := &fakeCursors{}
	h.disp = d
	if out := do(t, h, "C1:CRVA? HREL"); out != "C1:CRVA OFF\n" {
		t.Fatalf("cursors off: %q", out)
	}
	d.r = uimodel.CursorReadout{On: true, Time: [2]float64{-1e-6, 4e-6}, Trace: [2]float64{1, math.NaN()}, Level: [2]float64{2, -2}}
	if out, want := do(t, h, "C1:CRVA? HREL"), "C1:CRVA HREL,"+sciS(5e-6)+",2.00E+05Hz,"+sciV(1)+",****\n"; out != want {
		t.Errorf("HREL %q want %q", out, want)
	}
	if out, want := do(t, h, "C2:CRVA? VREL"), "C2:CRVA VREL,"+sciV(-4)+","+sciV(2)+","+sciV(-2)+"\n"; out != want {
		t.Errorf("VREL %q want %q", out, want)
	}
	d.r.Time[1] = d.r.Time[0]
	if out := do(t, h, "C1:CRVA? HREL"); !strings.Contains(out, ",****,") {
		t.Errorf("cursors on one another: %q", out)
	}
	if out := do(t, h, "C1:CRVA? XREL"); out != errHeader+"\n" {
		t.Fatalf("bad mode: %q", out)
	}
}

// With the scope's own panel zoomed in, CRVA? answers the time and the volts of
// the places its cursors are at, not of the same places of the whole screen.
// TRLC-LINKS: REQ-SDS-024
func TestCRVAWithThePanelZoomed(t *testing.T) {
	h, p := panelHandler(t, func(i int) uint8 { return uint8(28 + i/10) }) // a ramp over 2000 samples of 10 ns
	h.HandleLine([]byte("TDIV 2US\n"))
	if r := p.SheetSet("time.zoom", nil, "10x"); !r.OK {
		t.Fatalf("zoom: %+v", r)
	}
	placeCursors(t, p, "-500ns", "400ns") // on the zoomed screen of 2 us
	at := p.CursorReadout(0)
	if dt := at.Time[1] - at.Time[0]; math.Abs(dt-900e-9) > 1e-12 {
		t.Fatalf("the cursors are %g s apart, want 900 ns", dt)
	}
	want := "C1:CRVA HREL," + sciS(at.Time[1]-at.Time[0]) + "," + fmt.Sprintf("%.2EHz", 1/(at.Time[1]-at.Time[0])) + "," + sciV(at.Trace[0]) + "," + sciV(at.Trace[1]) + "\n"
	if out := do(t, h, "C1:CRVA? HREL"); out != want {
		t.Errorf("%q, the panel reads %q", out, want)
	}
	// on the ramp, the volts between the cursors are the time between them
	slope := (at.Trace[1] - at.Trace[0]) / (at.Time[1] - at.Time[0]) * 1e-7
	if step := h.fe.VdivV(0) / 25; math.Abs(slope-step) > .3*step {
		t.Errorf("a code each 100 ns is %g V, the cursors read %g V", step, slope)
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
