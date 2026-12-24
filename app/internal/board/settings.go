// ENGMODEL-OWNER-UNIT: FU-APP-SETTINGS

package board

import (
	"github.com/labeth/open-dso-core/instrument"
	settings "github.com/labeth/open-dso-core/settings"
)

// SettingsExtension is the board's part of the settings file: the trigger
// level as the comparator DAC code (level_code), as the file has always
// kept it.
type SettingsExtension struct{ Levels *Levels }

var _ settings.Extension = SettingsExtension{}

// CollectTrigger writes the instrument model's level into t as the
// comparator's code (the volts the model holds are that code's, so the
// code comes back exactly); 0 is the boot comparator, untouched. Without a
// model it is the code staged.
// TRLC-LINKS: REQ-SDS-089
func (x SettingsExtension) CollectTrigger(t *settings.Trigger) {
	l := x.Levels
	if l.m == nil {
		t.LevelCode = int(l.eng.Snapshot().TrigCode)
		return
	}
	s := l.m.State()
	t.LevelCode, t.LevelOwn = 0, false
	switch {
	case !s.Trigger.LevelInVolts(): // the level kept for the other types
		t.LevelCode = int(l.eng.Snapshot().TrigCode)
	case s.LevelSet:
		t.LevelOwn = s.Trigger.Type == instrument.TrigPulse
		t.LevelCode = int(clampCode(l.trigCodeOf(s.Trigger.LevelV(), s.Trigger.Source().Index)))
	}
}

// ApplyTrigger stages t's code. Code 0 (the boot comparator, untouched) is
// never staged; the range is checked in integers, as an out-of-range
// float-to-uint16 conversion is implementation-defined on ARMv7. A pulse
// trigger that did not run at the level (LevelOwn) is at its share of the
// swing again.
// TRLC-LINKS: REQ-SDS-072
func (x SettingsExtension) ApplyTrigger(t settings.Trigger) {
	if c := t.LevelCode; c > 0 && c <= 0xFFFF {
		x.Levels.SetTrigLevelCode(uint16(c)) // clamps to the operational window
	}
	if m := x.Levels.m; m != nil && !t.LevelOwn {
		m.PlacePulse()
	}
}
