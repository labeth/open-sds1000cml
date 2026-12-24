// ENGMODEL-OWNER-UNIT: FU-APP-ANALOG

package board

import (
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
)

// ShareTrigger adds what the core's own hook (instrument.CarryTrigger, which
// runs before it) leaves out of one trigger source, slope and level across the
// trigger types (instrument.Model.OnTrigType): the SDS1000CML+ has one
// comparator, on one channel, at one level, with one slope, whatever the type
// (ADR-CML-ONE-TRIGGER-SOURCE). A type without a slope setting keeps the slope
// too, and a type after one measured at shares of the swing gets the level the
// comparator had; a level never set stays unset. It runs under the model's
// lock.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-098
func (l *Levels) ShareTrigger(s *instrument.State, from instrument.TrigType) {
	before := s.Trigger
	before.Type = from
	n := len(s.Channels)
	if slope := before.Slope(); s.Trigger.SetSlope(slope, n) != nil {
		KeepSlope(s, slope)
	}
	c, ok := l.eng.(*ModelCodes)
	if !ok || before.LevelInVolts() || !s.Trigger.LevelInVolts() && !s.Trigger.LevelIsShare() {
		return
	}
	if code := c.level(); code != 0 && s.Trigger.SetPanelLevel(l.trigVoltsOf(code, s.Trigger.Source().Index), n) == nil {
		s.LevelSet = true
	}
}

// KeepSlope keeps the comparator's slope on the stages of a running type
// without a slope setting of its own (video; instrument.Model.OnTrigSlope),
// so it reads back and the type after it takes it on.
// TRLC-LINKS: REQ-SDS-011
func KeepSlope(s *instrument.State, slope hal.Slope) {
	c := s.Trigger.Running()
	for i := range c.Stages {
		c.Stages[i].Levels.Slope = slope
	}
}
