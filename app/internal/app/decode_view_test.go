// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/framecalc"
	"github.com/labeth/open-dso-core/uimodel/wsview"
)

// uartWave is a line of 50 MBd whose packets of fourteen bytes, one every 3.6
// us, are more than one decode of the longest record takes.
func uartWave(_ uint32, ns float64) float64 {
	const packet = 3600
	at := math.Mod(math.Mod(ns, packet)+packet, packet) / 20 // bits
	if at >= 140 {
		return 40
	}
	if bit := int(at) % 10; bit == 9 || bit > 0 && 0x55>>(bit-1)&1 == 1 {
		return 40
	}
	return -40
}

// On a stopped longest record the bus is decoded where the plot is: at its far
// ends too, once the view moves there, and always at the trigger; the list says
// which stretch of the record it is of.
// TRLC-LINKS: REQ-SDS-164
func TestTheDecodeFollowsTheView(t *testing.T) {
	r := newRecordRig(t, uartWave)
	set := func(row string, v float64) {
		if a := r.post("/api/sheets/set", fmt.Sprintf(`{"row":%q,"value":%g}`, row, v)); !strings.Contains(a, `"ok":true`) {
			t.Fatalf("%s = %g: %s", row, v, a)
		}
	}
	r.deepRecord(2)
	r.stop()
	r.post("/api/panel", `{"workspace":"bus"}`)
	set("bus.protocol", framecalc.ProtoUART)
	set("bus.baud", 50e6)
	set("time.zoom", 20)
	const n = 1 << 20
	for _, pan := range []float64{0, 45, -45, 20} {
		set("time.zoom_pos", pan)
		at := int((.5 + pan/100) * n)
		var bus wsview.BusPane
		view, trigger := false, false
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end) && !view; time.Sleep(20 * time.Millisecond) {
			r.drain("/api/screen.png")
			_, v := r.UI.Snapshot()
			if v.Bus == nil {
				continue
			}
			bus = *v.Bus
			trigger = false
			for _, m := range bus.Marks {
				view = view || m.I0 <= at+1800 && m.I1 >= at-1800
				trigger = trigger || m.I0 <= n/2+1800 && m.I1 >= n/2-1800
			}
		}
		if !view || !trigger {
			t.Errorf("view at %g %%: %d packets, at the view %v, at the trigger %v; %q", pan, len(bus.Marks), view, trigger, bus.Caption)
		}
		if c := bus.Caption; !strings.Contains(c, "around the view") || !strings.Contains(c, "the record is 2.1") {
			t.Errorf("view at %g %%: the list says %q", pan, c)
		}
	}
}
