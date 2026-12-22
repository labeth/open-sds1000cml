// ENGMODEL-OWNER-UNIT: FU-APP-PANEL

package panel

import (
	"testing"

	"github.com/labeth/open-dso-core/hal"
)

// The key table is the decoder's: every event the matrix decode makes
// passes the table's check, up to the most detents a read reports.
// TRLC-LINKS: REQ-SDS-135
func TestTableIsTheDecoders(t *testing.T) {
	tab := Table()
	if err := tab.Validate(); err != nil {
		t.Fatal(err)
	}
	var evs []hal.InputEvent
	for i := range 4 {
		for bit := range 16 {
			d := seeded()
			m := idle()
			m[i] &^= 1 << uint(bit)
			for _, ev := range withReleases(d.decode(m, false)) {
				if ev.Key != "" { // an unwired position only wakes the screen
					evs = append(evs, ev)
				}
			}
		}
	}
	for _, k := range knobs {
		for _, raw := range []uint16{1, 5, 9, 12, knobMax} {
			for _, bit := range []uint{k.bitLo, k.bitHi} {
				m := idle()
				m[k.selIdx] &^= 1 << bit
				m[4] = raw
				if ev, ok := knobOf(m); ok && ev.Knob == k.name {
					evs = append(evs, ev)
				}
			}
		}
	}
	if len(evs) < len(keyCodes)+len(knobs) {
		t.Fatalf("only %d events decoded", len(evs))
	}
	for _, ev := range evs {
		if err := tab.Check(ev, 1); err != nil {
			t.Errorf("%+v: %v", ev, err)
		}
	}
	for _, k := range tab.Keys {
		if got, _ := k.Press(1); len(got) != 2 || !got[0].Down || got[1].Down {
			t.Errorf("%s: the table presses %+v, the panel reports a press and its release", k.Panel, got)
		}
	}
}
