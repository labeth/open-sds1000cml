// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"slices"
	"testing"

	"github.com/labeth/open-dso-core/decode"
	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestPlanHardwarePacket(t *testing.T) {
	const all = 1<<6 | 1<<8 | 1<<10
	base := core.SerialParams{HaveThr: true, Threshold: 128, ChA: 1}
	with := func(f func(*core.SerialParams)) core.SerialParams { p := base; f(&p); return p }
	for _, c := range []struct {
		name  string
		p     core.SerialParams
		mask  uint16
		arinc uint32
		want  sramcapture.PacketTriggerConfig
	}{
		{"can-fd", with(func(p *core.SerialParams) {
			p.Proto, p.Baud, p.DataBaud, p.Bytes = core.SerCAN, 1000000, 5000000, []int{1, 2, 3, 4, 5, 6, 7, 8}
		}), all, 0, sramcapture.PacketTriggerConfig{Enabled: true, Protocol: 6, Channel: 1, Ticks: 32000, Aux: 6400, Pattern: 0x0102030405060708, Length: 8}},
		{"can-too-long", with(func(p *core.SerialParams) { p.Proto, p.Baud, p.Bytes = core.SerCAN, 1000000, make([]int, 9) }), all, 0, sramcapture.PacketTriggerConfig{}},
		{"can-too-fast", with(func(p *core.SerialParams) { p.Proto, p.Baud = core.SerCAN, 20000000 }), all, 0, sramcapture.PacketTriggerConfig{}},
		{
			"flexray", with(func(p *core.SerialParams) { p.Proto, p.Baud, p.Bytes = core.SerFlexRay, 10000000, []int{0x55} }), all, 0,
			sramcapture.PacketTriggerConfig{Enabled: true, Protocol: 10, Channel: 1, Ticks: 3200, Pattern: 0x55, Length: 1},
		},
		{
			"can-resting-low", with(func(p *core.SerialParams) { p.Proto, p.Baud, p.Inverted = core.SerCAN, 500000, true }), all, 0,
			sramcapture.PacketTriggerConfig{Enabled: true, Protocol: 6, Channel: 1, Inverted: true, Ticks: 64000, Aux: 64000},
		},
		{
			"flexray-resting-low", with(func(p *core.SerialParams) { p.Proto, p.Baud, p.Inverted = core.SerFlexRay, 10000000, true }), all, 0,
			sramcapture.PacketTriggerConfig{Enabled: true, Protocol: 10, Channel: 1, Inverted: true, Ticks: 3200},
		},
		{"flexray-absent", with(func(p *core.SerialParams) { p.Proto, p.Baud = core.SerFlexRay, 10000000 }), 1 << 6, 0, sramcapture.PacketTriggerConfig{}},
		{
			"arinc", with(func(p *core.SerialParams) { p.Proto, p.Baud, p.Bytes = core.SerARINC, 100000, []int{0x2abcd} }), all, 0x8d72a15c,
			sramcapture.PacketTriggerConfig{Enabled: true, Protocol: 8, Channel: 1, Ticks: 1250, Aux: 0x8d72a15c, Pattern: 0x7ffff<<42 | 0x2abcd<<10},
		},
		{
			"arinc-any", with(func(p *core.SerialParams) { p.Proto, p.Baud = core.SerARINC, 12500 }), all, 0x8d72a15c,
			sramcapture.PacketTriggerConfig{Enabled: true, Protocol: 8, Channel: 1, Ticks: 10000, Aux: 0x8d72a15c},
		},
		{"arinc-no-levels", with(func(p *core.SerialParams) { p.Proto, p.Baud = core.SerARINC, 100000 }), all, 0, sramcapture.PacketTriggerConfig{}},
		{"arinc-two-words", with(func(p *core.SerialParams) { p.Proto, p.Baud, p.Bytes = core.SerARINC, 100000, []int{1, 2} }), all, 0x8d72a15c, sramcapture.PacketTriggerConfig{}},
		{"auto-threshold", with(func(p *core.SerialParams) { p.Proto, p.Baud, p.HaveThr = core.SerCAN, 500000, false }), all, 0, sramcapture.PacketTriggerConfig{}},
		{"uart", with(func(p *core.SerialParams) { p.Proto, p.Baud = core.SerUART, 115200 }), all, 0, sramcapture.PacketTriggerConfig{}},
	} {
		if got := PlanHardwarePacket(&c.p, c.mask, c.arinc); got != c.want {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
	}
	m := PlanHardwareManchester(&core.SerialParams{Proto: core.SerManchester, Baud: 1000000, HaveThr: true, Threshold: 128, IEEE: true, MSB: true, Bits: 16, Bytes: []int{0xA55A, 0x0FF0}})
	if m != (sramcapture.ManchesterTriggerConfig{Enabled: true, IEEE: true, MSB: true, Bits: 16, BitTicks: 125, Pattern: 0xA55A0FF0, Length: 2}) {
		t.Fatalf("Manchester %+v", m)
	}
	if m := PlanHardwareManchester(&core.SerialParams{Proto: core.SerManchester, Baud: 1000000, HaveThr: true, Bytes: []int{256}}); m.Enabled {
		t.Fatal("a word wider than the default eight bits was accepted")
	}
}

// The FPGA's integer slicer must classify every code exactly as the
// decoder's float thresholds do.
// TRLC-LINKS: REQ-SDS-018
func TestARINCLevelsMatchDecoder(t *testing.T) {
	for _, rails := range [][3]int{{128, 210, 40}, {120, 200, 60}, {131, 180, 90}, {100, 250, 5}} {
		var codes []uint8
		for i := range 4000 {
			v := rails[0]
			switch i % 20 {
			case 0, 1, 2:
				v = rails[1]
			case 10, 11:
				v = rails[2]
			}
			codes = append(codes, uint8(v+(i*7)%3-1))
		}
		p := core.SerialParams{Proto: core.SerARINC, Baud: 100000, HaveThr: true, Threshold: float64(rails[0])}
		aux := ArincLevels(codes, p)
		if aux == 0 {
			t.Fatalf("rails %v: no levels", rails)
		}
		_, hi, lo, exitHi, exitLo, reason := decode.ARINC429Levels(codes, decode.ARINC429Cfg{Bitrate: p.Baud, Threshold: p.Threshold, HaveThr: true})
		if reason != "" {
			t.Fatal(reason)
		}
		h, l, eh, el := int(aux>>8&0xff), int(aux&0xff), int(aux>>24), int(aux>>16&0xff)
		for c := range 256 {
			v := float64(c)
			if (v >= hi) != (c >= h) || (v <= lo) != (c <= l) || (v < exitHi) != (c < eh) || (v > exitLo) != (c > el) {
				t.Fatalf("rails %v code %d: float %.2f %.2f %.2f %.2f integer %d %d %d %d", rails, c, hi, lo, exitHi, exitLo, h, l, eh, el)
			}
		}
	}
}

// A match longer than a receiver's own four bytes needs the same image as a short one:
// the sequence trigger matches it on the receiver of that image.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-229
func TestALongMatchKeepsItsImage(t *testing.T) {
	uart := core.SerialParams{Proto: core.SerUART, ChA: 0, Baud: 115200, Bits: 8, Parity: "even", Threshold: 128, HaveThr: true}
	fine := core.SerialParams{Proto: core.SerSPI, ChA: 0, ChB: 1, Threshold: 128, HaveThr: true, ThresholdB: 128, HaveThrB: true, SPIClockHz: 1e6, Fine: true}
	for name, p := range map[string]core.SerialParams{"UART 8E1": uart, "fine SPI": fine} {
		short := ProtocolImage(p)
		p.Bytes = []int{1, 2, 3, 4, 5}
		if long := ProtocolImage(p); short != ImageFast || long != short {
			t.Errorf("%s: image %q for no bytes, %q for five", name, short, long)
		}
	}
}

// A bus without a bit rate of its own is triggered on without one: SENT has its tick,
// SD card, PDI and cJTAG their clock line.
// TRLC-LINKS: REQ-SDS-013
func TestBusesWithoutARateNeedNone(t *testing.T) {
	for name, proto := range map[string]int{"SENT": core.SerSENT, "SD card": core.SerSDCard, "PDI": core.SerPDI, "cJTAG": core.SerCJTAG} {
		p := core.SerialParams{Proto: proto, ChA: 0, ChB: 1, Threshold: 128, HaveThr: true, ThresholdB: 128, HaveThrB: true, TickNs: 3000}
		on := PlanHardwareSymbol(&p).Enabled
		if proto == core.SerSENT {
			on = PlanHardwareSENT(&p).Enabled
		}
		if !on || !SerialThresholdOK(&p) {
			t.Errorf("%s without a baud rate: planned %v, usable %v", name, on, SerialThresholdOK(&p))
		}
	}
	if p := (core.SerialParams{Proto: core.SerCAN, Threshold: 128, HaveThr: true}); SerialThresholdOK(&p) {
		t.Error("CAN without a rate")
	}
}

// ARINC 429's levels that a larger V/div puts on one code, or an offset beyond the
// codes, are refused when the trigger is set, not at every arm after it.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestARINCLevelsOnOneCodeAreRefused(t *testing.T) {
	p := core.SerialParams{Proto: core.SerARINC, Baud: 100000, Threshold: 128, HaveThr: true}
	for _, arinc := range []uint32{0x82808280, 0x8d80a180, 0xff72ff5c, 0x72008d00, 0x728da15c} {
		if c := PlanHardwarePacket(&p, 0xffff, arinc); c.Enabled {
			t.Errorf("levels %#x are taken: %+v", arinc, c)
		}
	}
	if !PlanHardwarePacket(&p, 0xffff, 0x8d72a15c).Enabled {
		t.Error("good levels are refused")
	}
}

// The typed I2C and SPI triggers are not offered: the receivers take them from the bus
// trigger only, which says the clock line and rate they need.
// TRLC-LINKS: REQ-SDS-013
func TestOnlyWhatCanBeProgrammedIsOffered(t *testing.T) {
	c := trigCapsOf(Caps{UART: true, I2C: true, SPI: true})
	if !slices.Contains(c.Protocols, "uart") || slices.Contains(c.Protocols, "i2c") || slices.Contains(c.Protocols, "spi") {
		t.Errorf("offered: %v", c.Protocols)
	}
	if _, ok := c.Nodes[hal.NodeProtocol]; !ok {
		t.Error("no bus trigger")
	}
	if _, ok := trigCapsOf(Caps{SampleSPI: true}).Nodes[hal.NodeProtocol]; !ok {
		t.Error("no bus trigger on an image with SPI alone")
	}
}

// A FlexRay rate whose bit window the receiver's 24-bit product cannot hold is
// refused, not read with a wrong window.
// TRLC-LINKS: REQ-SDS-013
func TestAFlexRayRateTheWindowCannotHoldIsRefused(t *testing.T) {
	for _, baud := range []int{10000, 100000, 293000, 294000, 2500000, 10000000} {
		p := core.SerialParams{Proto: core.SerFlexRay, Baud: baud, HaveThr: true, Threshold: 128}
		c := PlanHardwarePacket(&p, 1<<core.SerFlexRay, 0)
		if holds := q8Ticks(baud)*154 < 1<<24; c.Enabled != holds {
			t.Errorf("%d bit/s: taken %v", baud, c.Enabled)
		}
		cfg := sramcapture.Config{PreWords: 1, PostWords: 1, Normal: true, Packet: sramcapture.PacketTriggerConfig{Enabled: true, Protocol: sramcapture.PacketFlexRay, Ticks: q8Ticks(baud)}}
		if err := cfg.Check(); (err == nil) != c.Enabled {
			t.Errorf("%d bit/s: the configuration: %v", baud, err)
		}
	}
}
