// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// pageScale and pageVpp are C1's volts a code (or a 256th of one) and its peak
// to peak in a frame's header.
var (
	pageScale = regexp.MustCompile(`"per_code_v":([0-9.e+-]+)`)
	pageVpp   = regexp.MustCompile(`"vpp":([0-9.e+-]+)`)
)

// One signal reads the same at 2, 5 and 10 mV/div, the record's own volts, the
// SCPI measurement, the SCPI waveform's gain and the web page's frame alike,
// and a level of 2 mV triggers at 2 mV: the first two steps are the third's
// range drawn larger. (The level was programmed 5 and 2.5 times too far out.)
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func TestTheSameSignalReadsTheSameAtEveryStep(t *testing.T) {
	const (
		perCode = 400e-6
		codes   = 10 // the signal: +-4 mV, 1 kHz
	)
	r := newRecordRig(t, func(_ uint32, ns float64) float64 {
		if math.Mod(ns+1e9, 1e6) < 5e5 {
			return codes
		}
		return -codes
	})
	for _, vdiv := range []float64{.010, .005, .002} {
		name := fmt.Sprintf("%g mV/div", vdiv*1e3)
		n := r.seq()
		r.set(func(s *instrument.State) {
			s.Running, s.TimeDivS, s.DelayS, s.Sweep = true, 500e-6, 0, hal.NormalSweep
			s.Channels[0].VoltsDiv, s.Channels[0].OffsetV = vdiv, 0
			s.Trigger.Active().Stages[0].Levels.High = .002
		})
		var sc sample.Scale
		r.after(n+2, "picture at "+name, func(f *sample.Frame) bool {
			sc = f.Traces[0].Scale
			return f.Snapshot.TdivS == 500e-6 && r.Model.State().Channels[0].VoltsDiv == vdiv
		})
		near := func(what string, got, want, tol float64) {
			t.Helper()
			if !(math.Abs(got-want) <= tol) {
				t.Errorf("%s: %s %g, want %g", name, what, got, want)
			}
		}
		near("the record's volts a code", sc.PerCode, perCode, 1e-9)
		near("the trigger's code", float64(r.mem.armed.Load().TriggerLevel), 128+5, 2) // the level DAC's step is 1.1 mV

		reply := strings.TrimSpace(string(r.SCPI.Exec([]byte("C1:PAVA? PKPK"))))
		v, err := strconv.ParseFloat(strings.TrimRight(reply[strings.LastIndex(reply, ",")+1:], "V"), 64)
		if err != nil {
			t.Fatalf("%s: %q: %v", name, reply, err)
		}
		near("the SCPI peak to peak", v, 2*codes*perCode, 1.5*perCode)

		desc := string(r.SCPI.Exec([]byte("C1:WF? DESC")))
		at := strings.Index(desc, "WAVEDESC")
		if at < 0 || len(desc) < at+160 {
			t.Fatalf("%s: no waveform descriptor in %d bytes", name, len(desc))
		}
		near("the SCPI waveform's gain", float64(math.Float32frombits(binary.LittleEndian.Uint32([]byte(desc[at+156:at+160])))), perCode, 1e-8)

		res, err := http.Get(r.url + "/api/frame.bin?since=0&cols=800&full=1&waitms=1000") //nolint:noctx // the test's own server
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK || len(body) < 4 {
			t.Fatalf("%s: frame: %s %q %v", name, res.Status, body[:min(len(body), 200)], err)
		}
		first := func(re *regexp.Regexp) float64 {
			m := re.FindSubmatch(body)
			if m == nil {
				t.Fatalf("%s: no %s in the page's frame: %q", name, re, body[:min(len(body), 400)])
			}
			v, err := strconv.ParseFloat(string(m[1]), 64)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		vpc := first(pageScale)
		if vpc < perCode/2 {
			vpc *= 256 // in 256ths of a code
		}
		near("the page's volts a code", vpc, perCode, 1e-9)
		near("the page's peak to peak", first(pageVpp), 2*codes*perCode, 1.5*perCode)
	}
}
