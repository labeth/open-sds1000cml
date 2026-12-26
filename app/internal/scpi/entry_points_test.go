// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"errors"
	"slices"
	"testing"

	"github.com/labeth/open-dso-core/uimodel/panel"
)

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

// runDisplay is a panel that takes or refuses run control.
type runDisplay struct {
	fakeDisplay
	asks   []int
	forced int
	refuse error
}

// TRLC-LINKS: REQ-SDS-024
func (d *runDisplay) RunControl(ask int) (bool, error) {
	d.asks = append(d.asks, ask)
	return true, d.refuse
}

// TRLC-LINKS: REQ-SDS-024
func (d *runDisplay) ForceNow() error { d.forced++; return d.refuse }

// ARM, STOP, TRMD and FRTR go through the panel's own run control, which a bus
// stream refuses: the error is answered, and the engine is not told past it.
// TRLC-LINKS: REQ-SDS-024
func TestRunCommandsAreThePanels(t *testing.T) {
	h, fs, _ := newHFE(t)
	d := &runDisplay{}
	h.disp = d
	calls := len(fs.calls)
	if got := do(t, h, "TRMD AUTO;TRMD NORM;TRMD SINGLE;TRMD STOP;ARM;STOP;FRTR"); got != "" {
		t.Fatalf("answers %q", got)
	}
	if want := []int{panel.RunAuto, panel.RunNormal, panel.RunSingle, panel.RunStop, panel.RunSingle, panel.RunStop}; !slices.Equal(d.asks, want) || d.forced != 1 {
		t.Errorf("the panel was asked %v, forced %d times, want %v and one", d.asks, d.forced, want)
	}
	if len(fs.calls) != calls {
		t.Errorf("the engine was set past the panel: %v", fs.calls[calls:])
	}
	d.refuse = errors.New("the bus stream is running - Run/Stop stops it")
	for _, cmd := range []string{"TRMD AUTO", "TRMD SINGLE", "ARM", "FRTR"} {
		if got := do(t, h, cmd); got != "Settings conflict\n" {
			t.Errorf("%s refused by the panel answers %q", cmd, got)
		}
	}
}
