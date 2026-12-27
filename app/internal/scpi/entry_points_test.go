// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"errors"
	"slices"
	"testing"
	"time"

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

// A probe factor is taken by the one rule of every way to set it: 1 to 10000.
// TRLC-LINKS: REQ-SDS-024
func TestATTNTakesTheScopesProbeFactors(t *testing.T) {
	h, _, fe := newHFE(t)
	if got := do(t, h, "C1:ATTN 20;C1:ATTN?"); got != "C1:ATTN 20\n" || fe.probe[0] != 20 {
		t.Errorf("a factor of 20: %q, the front end has %g", got, fe.probe[0])
	}
	for _, v := range []string{"0.5", "0", "20000", "1E30"} {
		if got := do(t, h, "C1:ATTN "+v); got != "Data out of range\n" || fe.probe[0] != 20 {
			t.Errorf("C1:ATTN %s: %q, the front end has %g", v, got, fe.probe[0])
		}
	}
}

// Peak detect is refused where the scope has none, as on its ACQ tab, and ACQW?
// answers the mode the records are taken in.
// TRLC-LINKS: REQ-SDS-024
func TestACQWAnswersWhatIsRecorded(t *testing.T) {
	h, fs, _ := newHFE(t)
	fs.stats.PeakWhy = "for 200 us/div and slower"
	calls := len(fs.calls)
	if got := do(t, h, "ACQW PEAK_DETECT"); got != "Settings conflict\n" || len(fs.calls) != calls {
		t.Errorf("peak detect where there is none: %q, the engine got %v", got, fs.calls[calls:])
	}
	fs.stats.AcqMode = 3 // chosen where there was one
	if got := do(t, h, "ACQW?"); got != "ACQW SAMPLING\n" {
		t.Errorf("normal records answer %q", got)
	}
	fs.stats.PeakWhy = ""
	if got := do(t, h, "ACQW?"); got != "ACQW PEAK_DETECT\n" {
		t.Errorf("peak detect answers %q", got)
	}
}

// holdScope is a scope with a trigger holdoff.
type holdScope struct{ *fakeScope }

// TRLC-LINKS: REQ-SDS-024
func (s holdScope) SetHoldoff(sec float64) float64 { s.stats.HoldoffS = sec; return sec }

// TRSE's hold-off field is the scope's: HT,OFF ends a holdoff set on the panel,
// and TRSE? tells one that is on.
// TRLC-LINKS: REQ-SDS-024
func TestTRSETellsAndEndsTheHoldoff(t *testing.T) {
	h, fs, _ := newHFE(t)
	h.sc = holdScope{fs}
	fs.stats.HoldoffS = 1e-3
	if got := do(t, h, "TRSE EDGE,SR,C2;TRSE?"); got != "TRSE EDGE,SR,C2,HT,TI,HV,1E-03S\n" {
		t.Errorf("with a holdoff of 1 ms: %q", got)
	}
	if got := do(t, h, "TRSE EDGE,SR,C2,HT,OFF;TRSE?"); got != "TRSE EDGE,SR,C2,HT,OFF\n" || fs.stats.HoldoffS != 0 {
		t.Errorf("HT,OFF: %q, the holdoff is %g s", got, fs.stats.HoldoffS)
	}
}

// sideSetups is a setup memory whose every call asks the handler something, as
// another session, or the panel that applies the setup, does.
type sideSetups struct {
	h  *Handler
	in []string
}

// TRLC-LINKS: REQ-SDS-024
func (s *sideSetups) ask(what string) error {
	done := make(chan struct{})
	go func() { s.h.eng.Do(func() {}); close(done) }()
	select {
	case <-done:
		s.in = append(s.in, what)
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("the handler is held")
	}
}

// TRLC-LINKS: REQ-SDS-024
func (s *sideSetups) SaveSetup(int) error { return s.ask("save") }

// TRLC-LINKS: REQ-SDS-024
func (s *sideSetups) RecallSetup(int) error { return s.ask("recall") }

// TRLC-LINKS: REQ-SDS-024
func (s *sideSetups) SaveSetupFile(string) error { return s.ask("save file") }

// TRLC-LINKS: REQ-SDS-024
func (s *sideSetups) RecallSetupFile(string) error { return s.ask("recall file") }

// A setup saved or recalled over SCPI does not hold the other sessions, nor what
// the panel asks of SCPI while it applies it.
// TRLC-LINKS: REQ-SDS-024
func TestSetupsDoNotHoldTheHandler(t *testing.T) {
	h, _, _ := newHFE(t)
	s := &sideSetups{h: h}
	h.SetSetupMemory(s)
	if got := do(t, h, "*SAV 1;*RCL 1;STPN DISK,UDSK,FILE,'A.SET';RCPN DISK,UDSK,FILE,'A.SET'"); got != "" {
		t.Fatalf("answers %q", got)
	}
	if want := []string{"save", "recall", "save file", "recall file"}; !slices.Equal(s.in, want) {
		t.Errorf("done %q, want %q", s.in, want)
	}
}

// busyDisplay is a panel that does not come to a button in time.
type busyDisplay struct{ fakeDisplay }

// TRLC-LINKS: REQ-SDS-024
func (*busyDisplay) InjectButtonWait(string, time.Duration) bool { return false }

// *RST says when the panel did not come to its Default Setup.
// TRLC-LINKS: REQ-SDS-024
func TestRSTSaysWhenThePanelIsBusy(t *testing.T) {
	h, _, _ := newHFE(t)
	h.disp = &busyDisplay{}
	if got := do(t, h, "*RST"); got != "Settings conflict\n" {
		t.Errorf("*RST answers %q", got)
	}
}
