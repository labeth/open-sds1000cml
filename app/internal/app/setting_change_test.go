// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"encoding/json"
	"math"
	"net/http"
	"sync"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/webserver/wire"
)

// A V/div changed on the scope or over SCPI: from that moment no reply of the
// page's server has the new scale with numbers of a capture taken at the old
// one, and none of its statuses names the new V/div with the settings before.
// (On the scope the page showed the old numbers under the new V/div for 77 to
// 144 ms.)
// TRLC-LINKS: REQ-SDS-163, REQ-SDS-164
func TestNoReplyPairsANewScaleWithOldNumbers(t *testing.T) {
	r := newRecordRig(t, func(_ uint32, ns float64) float64 { return 40 * math.Sin(ns/2e3) })
	pageC1(t, r.Env, r.url, 0, func(*sample.Frame) bool { return true })
	var mu sync.Mutex
	at := map[uint64]float64{} // each settings generation's V/div
	note := func() {
		s := r.Model.State()
		mu.Lock()
		at[s.ScaleGen] = s.Channels[0].VoltsDiv
		mu.Unlock()
	}
	note()
	differ := func(a, b float64) bool { return math.Abs(a-b) > .1*b }
	stop, done := make(chan struct{}), make(chan struct{})
	type paired struct {
		gen uint64
		div float64
	}
	var statuses []paired
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			var st struct {
				Vdiv1    float64 `json:"vdiv1"`
				ScaleGen uint64  `json:"scale_gen"`
			}
			if err := json.Unmarshal(ask(t, http.MethodGet, r.url+"/api/status", ""), &st); err != nil {
				t.Error(err)
				return
			}
			statuses = append(statuses, paired{st.ScaleGen, st.Vdiv1})
		}
	}()
	end := sync.OnceFunc(func() { close(stop); <-done })
	defer end()
	drawnAlone := 0
	for i := range 24 {
		switch i % 4 {
		case 0:
			r.c.scpi.HandleLine([]byte("C1:VDIV 5V\n"))
		case 1:
			r.c.scpi.HandleLine([]byte("C1:VDIV 2V\n"))
		case 2:
			r.c.pc.Input(hal.InputEvent{Source: hal.FromPanel, Kind: hal.KnobEvent, Knob: "ch1vdiv", Steps: 1})
		case 3:
			r.c.pc.Input(hal.InputEvent{Source: hal.FromPanel, Kind: hal.KnobEvent, Knob: "ch1vdiv", Steps: -1})
		}
		note()
		now := r.c.afe.VdivV(0)
		for range 4 {
			f, err := wire.DecodeFrame(ask(t, http.MethodGet, r.url+"/api/frame.bin?since=0&cols=1000&full=1", ""))
			if err != nil || len(f.Traces) == 0 {
				t.Fatalf("the page's reply: %v, %+v", err, f.Header)
			}
			tr := &f.Traces[0]
			drawn := math.Abs(tr.Scale.PerCodeV) * tr.Scale.CodesPerDiv
			if differ(drawn, now) {
				t.Fatalf("change %d: drawn at %g V/div, the scope is at %g", i, drawn, now)
			}
			mu.Lock()
			taken, known := at[f.Header.ScaleGen]
			mu.Unlock()
			if !known || !differ(taken, now) {
				continue
			}
			if tr.Meas != nil {
				t.Fatalf("change %d: numbers of a capture at %g V/div (%g Vpp) on the scale of %g V/div", i, taken, tr.Meas.Vpp, now)
			}
			drawnAlone++
		}
	}
	end()
	if drawnAlone == 0 {
		t.Error("no reply came between a change and its first capture: nothing was tested")
	}
	for _, s := range statuses {
		if div, ok := at[s.gen]; ok && differ(s.div, div) {
			t.Fatalf("a status has %g V/div with the settings of %g V/div", s.div, div)
		}
	}
}
