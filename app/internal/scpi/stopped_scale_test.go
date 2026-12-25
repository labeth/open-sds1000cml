// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"encoding/binary"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000-board/analog"
)

// ladderFE is fakeFE with the front end's V/div steps.
type ladderFE struct{ *fakeFE }

// TRLC-LINKS: REQ-SDS-024
func (f ladderFE) Ladder(ch int) (steps []hal.Step) {
	for _, d := range analog.Detents {
		steps = append(steps, hal.Step{VoltsDiv: d.VdivV * f.probe[ch], Zoom: float64(d.Zoom)})
	}
	return steps
}

// A stopped record keeps its volts over SCPI whatever V/div is set since, and
// makes ten times the volts behind a tenfold probe factor: a measurement, a
// time cursor's volts, and a waveform's raw codes read with its descriptor.
// TRLC-LINKS: REQ-SDS-021, REQ-SDS-024
func TestAStoppedRecordKeepsItsVoltsOverSCPI(t *testing.T) {
	h, fs, fe := newHFE(t)
	h.fe = ladderFE{fe}
	h.disp = &fakeCursors{on: true, x: [2]float64{.25, .75}}
	do(t, h, "CHDR OFF")
	do(t, h, "C1:VDIV 1V")
	tr := &fs.frame.Traces[0]
	tr.Format, tr.CodesPerDiv, tr.Probe = sample.Format8, 25, 1
	tr.Scale = sample.Scale{Zero: 128, PerCode: .04}
	for i := range tr.Codes8 { // 2 V pp: +1 V in the first half
		tr.Codes8[i] = 103
		if i < 1024 {
			tr.Codes8[i] = 153
		}
	}
	number := func(s string) float64 {
		t.Helper()
		v, err := strconv.ParseFloat(strings.TrimRight(strings.TrimSpace(s), "V"), 64)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		set   string
		times float64
	}{{"", 1}, {"C1:VDIV 2V", 1}, {"C1:VDIV 500mV", 1}, {"C1:ATTN 10", 10}, {"C1:VDIV 20V", 10}} {
		if tc.set != "" {
			do(t, h, tc.set)
		}
		pava := strings.Split(do(t, h, "C1:PAVA? PKPK"), ",")
		if v := number(pava[len(pava)-1]); math.Abs(v-2*tc.times) > .05*tc.times {
			t.Errorf("after %q: PAVA? PKPK %g V, want %g", tc.set, v, 2*tc.times)
		}
		cur := strings.Split(do(t, h, "C1:CRVA? HREL"), ",")
		if len(cur) < 5 {
			t.Fatalf("CRVA? = %q", cur)
		}
		if a, b := number(cur[3]), number(cur[4]); math.Abs(a-tc.times) > .05*tc.times || math.Abs(b+tc.times) > .05*tc.times {
			t.Errorf("after %q: the time cursors read %g and %g V, want %g and %g", tc.set, a, b, tc.times, -tc.times)
		}
		desc := h.HandleLine([]byte("C1:WF? DESC\n"))
		desc = desc[strings.Index(string(desc), "#9")+11:]
		gain := float64(math.Float32frombits(binary.LittleEndian.Uint32(desc[156:])))
		dat := h.HandleLine([]byte("C1:WF? DAT2\n"))
		first := float64(int8(dat[strings.Index(string(dat), "#9")+11]))
		if v := first * gain; math.Abs(v-tc.times) > .05*tc.times {
			t.Errorf("after %q: the waveform's first sample reads %g V by its descriptor, want %g", tc.set, v, tc.times)
		}
		if first != 25 {
			t.Errorf("after %q: the waveform's first code is %g, want the record's own 25", tc.set, first)
		}
	}
}
