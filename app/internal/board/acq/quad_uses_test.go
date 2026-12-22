// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"testing"

	"github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
)

// The one-channel mode is planned from the engine's own request: with C2
// off and nothing reading it the shown channel gets both converter paths;
// with a decoder, a measurement or the trigger on C2 the plan is the
// two-channel one, which holds C2's samples; and with every reader on the
// shown channel the mode stays.
// TRLC-LINKS: REQ-SDS-293
func TestQuadPlanOnlyWhenOneLineIsRead(t *testing.T) {
	ch := hal.Channel{On: true, VoltsDiv: .1, Probe: 1}
	base := instrument.State{Channels: []hal.Channel{ch, ch}, TimeDivS: 50e-9}
	base.Channels[1].On = false
	base.Trigger.Configs[instrument.TrigEdge] = instrument.DefaultTrigConfig(instrument.TrigEdge, 2)
	for _, c := range []struct {
		name   string
		uses   []string
		source int
		quad   bool
	}{
		{"nothing reads C2", nil, 0, true},
		{"the shown channel is measured", []string{"measured", ""}, 0, true},
		{"C2 is decoded", []string{"", "bus decode"}, 0, false},
		{"C2 is measured", []string{"", "measured"}, 0, false},
		{"the trigger reads C2", nil, 1, false},
	} {
		st := base.Clone()
		st.Uses = c.uses
		if err := st.Trigger.SetSource(hal.Source{Kind: hal.Analog, Index: c.source}, 2); err != nil {
			t.Fatal(err)
		}
		b, _ := quadBoard(c.source)
		b.SetWantedTrigger(st.TriggerSpec)
		p, err := b.Planner().Plan(engine.StateRequest(st))
		if err != nil {
			t.Fatal(err)
		}
		want := 2
		if c.quad {
			want = 1
		}
		if quadPlan(p) != c.quad || len(p.Request.Channels) != want {
			t.Errorf("%s: one-channel mode %v at %g s a sample, channels %v", c.name, quadPlan(p), p.SampleS, p.Request.Channels)
		}
	}
}
