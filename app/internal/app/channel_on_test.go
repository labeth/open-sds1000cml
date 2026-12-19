// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"slices"
	"testing"
)

// C2 turned off from the sheets reaches the instrument model, so the
// engine's request names C1 alone (the one-channel mode plans on it), and
// a V/div change of either channel, which projects the front end into the
// model, leaves it off; turned on again, both are requested.
// TRLC-LINKS: REQ-SDS-015, REQ-SDS-293
func TestChannelOffReachesTheRequest(t *testing.T) {
	r := modelRig(t)
	if res := r.pc.SheetSet("ch2.on", nil, "Off"); !res.OK {
		t.Fatalf("ch2.on Off: %+v", res)
	}
	if got := r.m.State().Request().Channels; !slices.Equal(got, []int{0}) {
		t.Fatalf("C2 off: the request names %v", got)
	}
	for ch := range 2 {
		if err := r.afe.SetVdivV(ch, .5); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.m.State().Request().Channels; !slices.Equal(got, []int{0}) || r.afe.ChannelOn(1) {
		t.Fatalf("after a V/div change: the request names %v, C2 on %v", got, r.afe.ChannelOn(1))
	}
	if res := r.pc.SheetSet("ch2.on", nil, "On"); !res.OK {
		t.Fatalf("ch2.on On: %+v", res)
	}
	if got := r.m.State().Request().Channels; !slices.Equal(got, []int{0, 1}) {
		t.Fatalf("C2 on again: the request names %v", got)
	}
}
