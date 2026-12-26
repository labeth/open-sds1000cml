// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import "testing"

// A setting obeys the same rule from SCPI as from the panel and the page.

// *RST turns an inverted channel upright for everybody who was told it was
// inverted: the trigger's level and slope are mirrored with the trace, and
// stayed so.
// TRLC-LINKS: REQ-SDS-024, REQ-SDS-098
func TestRSTTellsThatAChannelIsUprightAgain(t *testing.T) {
	h, _, _ := newHFE(t)
	down := [2]bool{}
	h.OnInverted(func(ch int, on, _ bool) { down[ch] = on })
	do(t, h, "C1:INVS ON;C2:INVS ON")
	if down != [2]bool{true, true} {
		t.Fatalf("inverted: the trigger was told %v", down)
	}
	do(t, h, "*RST")
	if down != [2]bool{} || h.Inverted() != [2]bool{} {
		t.Errorf("after *RST the trigger holds %v upside down, the screen %v", down, h.Inverted())
	}
}
