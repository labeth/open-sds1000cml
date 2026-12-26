// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"testing"

	"github.com/labeth/open-dso-core/engine/fanout"
	"github.com/labeth/open-sds1000cml/app/internal/scpi"
)

// The trigger put on a channel that is off switches the channel on, from the
// panel, the page and SCPI alike.
// TRLC-LINKS: REQ-SDS-024, REQ-SDS-015
func TestATriggerOnAnOffChannelSwitchesItOn(t *testing.T) {
	r := newRecordRig(t, func(uint32, float64) float64 { return 0 })
	p := modelRig(t)
	h := scpi.New(scopeSource{p.ctl, fanout.NewFrames()}, p.afe, p.levels, p.pc, nil, t.Logf)
	off := func(res bool) {
		if !res {
			t.Fatal("a setting was not taken")
		}
	}
	for name, pick := range map[string]func(){
		"panel": func() { off(p.pc.SheetSet("trig.edge", nil, "C2 Rise").OK) },
		"SCPI":  func() { h.HandleLine([]byte("TRSE EDGE,SR,C2,HT,OFF")) },
	} {
		p.m.SetTrigSource(0)
		off(p.pc.SheetSet("ch2.on", nil, "Off").OK && !p.m.State().Channels[1].On)
		pick()
		if s := p.m.State(); !s.Channels[1].On || s.Trigger.Source().Index != 1 || !p.afe.ChannelOn(1) {
			t.Errorf("%s: C2 on %v, source %v", name, s.Channels[1].On, s.Trigger.Source())
		}
	}
	r.Model.SetTrigSource(0)
	r.post("/api/set", `{"control":"on","ch":1,"value":0}`)
	off(!r.Model.State().Channels[1].On)
	r.post("/api/set", `{"control":"trigsource","value":1}`)
	if s := r.Model.State(); !s.Channels[1].On || s.Trigger.Source().Index != 1 {
		t.Errorf("page: C2 on %v, source %v", s.Channels[1].On, s.Trigger.Source())
	}
}
