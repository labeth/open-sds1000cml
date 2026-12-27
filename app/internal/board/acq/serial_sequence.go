// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// i2cAddress is the flag of an I2C address byte in its event value.
const i2cAddress = 0x100

// PlanSequence maps the request into the hardware's event values: ARINC's
// data field sits at bits 10..28 of its word, an I2C data unit requires
// the address flag (bit 8) clear, and an I2C START is followed by the address
// byte (the flag set) its receiver sends after it, which also is the first
// event the address filter takes. Length zero means unplannable.
// TRLC-LINKS: REQ-SDS-013
func PlanSequence(p core.SerialParams) sramcapture.SequenceTriggerConfig {
	var c sramcapture.SequenceTriggerConfig
	elems := core.PatternOf(p)
	if len(elems) == 0 || len(elems) > sramcapture.SequenceMax {
		return c
	}
	dataOnly := true
	n := 0
	put := func(e sramcapture.SequenceElement) {
		if n < len(c.Elements) {
			c.Elements[n] = e
		}
		n++
	}
	for _, e := range elems {
		switch e.Kind {
		case core.PatternStart:
			dataOnly = false
			put(sramcapture.SequenceElement{Kind: sramcapture.SequenceStart})
			if p.Proto == core.SerI2C {
				put(sramcapture.SequenceElement{Kind: sramcapture.SequenceData, Value: i2cAddress, Mask: i2cAddress})
			}
		case core.PatternError:
			dataOnly = false
			put(sramcapture.SequenceElement{Kind: sramcapture.SequenceError})
		case core.PatternData:
			if allowed := core.UnitMask(p) | core.UnitFlags(p); e.Value < 0 || e.Mask < 0 || e.Value&^allowed != 0 || e.Mask&^allowed != 0 {
				return sramcapture.SequenceTriggerConfig{}
			}
			value, mask := uint32(e.Value&e.Mask), uint32(e.Mask) //nolint:gosec // G115: checked non-negative and within the unit mask above
			switch p.Proto {
			case core.SerARINC:
				value, mask = value<<10, mask<<10
			case core.SerI2C:
				mask |= i2cAddress
			}
			put(sramcapture.SequenceElement{Kind: sramcapture.SequenceData, Value: value, Mask: mask})
		default:
			return sramcapture.SequenceTriggerConfig{}
		}
	}
	if n > sramcapture.SequenceMax {
		return sramcapture.SequenceTriggerConfig{}
	}
	c.Length = uint8(n) //nolint:gosec // G115: at most SequenceMax elements
	c.Qualify = dataOnly && core.FramedProtocol(p.Proto)
	c.EndBadValue = p.Proto == core.SerManchester || p.Proto == core.SerARINC
	return c
}
