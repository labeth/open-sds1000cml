// ENGMODEL-OWNER-UNIT: FU-APP-PANEL

package panel

import (
	"slices"

	"github.com/labeth/open-dso-core/hal/keytable"
)

// knobMax is the most detents one knob event carries (the board's scan
// reports at most as many a read).
const knobMax = 200

// Table is this panel's key table: every wired key and knob push by the UI
// model's name (the PCB wiring has no other names), each sent as a press
// alone (the matrix decode reports no release), and every knob in the
// FPGA's priority order, its events carrying the detents turned since the
// last. The browser demo's panel is held to it.
// TRLC-LINKS: REQ-SDS-135
func Table() keytable.Table {
	var t keytable.Table
	codes := make([]int, 0, len(keyCodes))
	for c := range keyCodes {
		codes = append(codes, c)
	}
	slices.Sort(codes)
	for _, c := range codes {
		t.Keys = append(t.Keys, keytable.Key{Panel: keyCodes[c], Name: keyCodes[c], Release: true})
	}
	for _, k := range knobs {
		t.Knobs = append(t.Knobs, keytable.Knob{Panel: k.name, Name: k.name, Max: knobMax})
	}
	return t
}
