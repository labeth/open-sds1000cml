// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"errors"
	"slices"
	"testing"

	"github.com/labeth/open-dso-core/uimodel/panel"
)

// A setting obeys the same rule from the page as from the panel and SCPI.

// runPanel is a panel that takes or refuses run control.
type runPanel struct {
	fuzzPanel
	asks   []int
	runs   bool
	refuse error
}

// TRLC-LINKS: REQ-SDS-162
func (p *runPanel) RunControl(ask int) (bool, error) {
	p.asks = append(p.asks, ask)
	return p.runs, p.refuse
}

// The page's Run, Run/Stop and Single go through the panel's own run control:
// its answer is the button's state, its refusal the page's error.
// TRLC-LINKS: REQ-SDS-162
func TestPageRunControlIsThePanels(t *testing.T) {
	fs, p := &fakeScope{}, &runPanel{}
	s := newServer(fs, nil, p, nil)
	if out := post(t, s, "runtoggle", 0); out["ok"] != true || out["applied"] != 0.0 {
		t.Fatalf("a toggle that stopped a stream: %v", out)
	}
	p.runs = true
	if out := post(t, s, "runtoggle", 0); out["ok"] != true || out["applied"] != 1.0 {
		t.Fatalf("a toggle that started: %v", out)
	}
	post(t, s, "run", 1)
	post(t, s, "run", 0)
	if want := []int{panel.RunToggle, panel.RunToggle, panel.RunGo, panel.RunStop}; !slices.Equal(p.asks, want) || fs.running != nil {
		t.Errorf("the panel was asked %v, want %v; the engine was set past it: %v", p.asks, want, fs.running != nil)
	}
	p.refuse = errors.New("the bus stream is running - Run/Stop stops it")
	if out := post(t, s, "single", 1); out["ok"] != false || out["err"] != p.refuse.Error() {
		t.Errorf("a refused Single: %v", out)
	}
}
