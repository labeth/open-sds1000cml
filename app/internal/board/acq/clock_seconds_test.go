// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/labeth/open-dso-core/decode"
	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/testenv"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// fpgaSource is a file of the images' RTL.
func fpgaSource(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(testenv.RTLDir(t), name)) //nolint:gosec // G304: a test's own sources
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// found is re's first submatches in src.
func found(t *testing.T, src, re string) []string {
	t.Helper()
	m := regexp.MustCompile(re).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("the RTL has no %s", re)
	}
	return m[1:]
}

func number(t *testing.T, s string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// rtlClocks is the acquisition and the receiver clock's periods in seconds,
// from the PLL the images are built with (pll.v), not from the app's
// constants: a test that converts a count with them fails when the app plans
// for another clock.
func rtlClocks(t *testing.T) (coreS, halfS float64) {
	t.Helper()
	pll := fpgaSource(t, "pll.v")
	refS := number(t, found(t, pll, `\.inclk0_input_frequency\((\d+)\)`)[0]) * 1e-12
	found(t, pll, `assign c0=clocks\[(0)\];.*assign halfclk=clocks\[(2)\];`)
	period := func(re string) float64 {
		k := found(t, pll, re)
		return refS * number(t, k[1]) / number(t, k[0])
	}
	return period(`\.clk0_multiply_by\((\d+)\),\.clk0_divide_by\((\d+)\)`), period(`\.clk2_multiply_by\((\d+)\),\.clk2_divide_by\((\d+)\)`)
}

// receiverClock fails unless top.v clocks module on the clock named.
func receiverClock(t *testing.T, top, module, clock string) {
	t.Helper()
	if got := found(t, top, `(?m)^ *`+module+`\b[^;]*?\.clk\((\w+)\)`)[0]; got != clock {
		t.Errorf("%s runs on %s, the plan is for %s", module, got, clock)
	}
}

// Every serial receiver's programmed counts are the user's setting in real
// time: each case states a rate, the counts the planner makes of it, and the
// clock the FPGA counts them with (read from the RTL). A plan made for
// another scope's clock is off by that clock's ratio and fails here.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018, REQ-SDS-229
func TestReceiversCountTheUsersSeconds(t *testing.T) {
	_, half := rtlClocks(t)
	top := fpgaSource(t, "top.v")
	base := core.SerialParams{HaveThr: true, Threshold: 128, ChB: 1}
	with := func(proto, baud int) core.SerialParams { p := base; p.Proto, p.Baud = proto, baud; return p }
	q8 := func(v uint32) float64 { return float64(v) / 256 * half }
	whole := func(v uint32) float64 { return float64(v) * half }
	// a unit of the receivers on the samples: 1/32 of a sample, four samples a clock
	unit := half / 128
	const packets = 1<<6 | 1<<8 | 1<<10
	packet := func(p core.SerialParams) sramcapture.PacketTriggerConfig {
		return PlanHardwarePacket(&p, packets, 0x8d72a15c)
	}
	fd := with(core.SerCAN, 500000)
	fd.DataBaud = 2000000
	sent := with(core.SerSENT, 0)
	sent.TickNs = 3000
	uart := with(core.SerUART, 9600)
	uart.Bits, uart.Parity = 7, "even"
	fastUART := with(core.SerUART, 25000000)
	spi := with(core.SerSPI, 0)
	spi.SPIClockHz = 200000
	for _, c := range []struct {
		name, module string
		got, want    float64 // seconds
		step         float64 // the register's step
	}{
		{"CAN 500 kbit/s", "can_trigger", q8(packet(fd).Ticks), 2e-6, half / 256},
		{"CAN FD data 2 Mbit/s", "can_trigger", q8(packet(fd).Aux), 500e-9, half / 256},
		{"FlexRay 10 Mbit/s", "flexray_trigger", q8(packet(with(core.SerFlexRay, 10000000)).Ticks), 100e-9, half / 256},
		{"ARINC 429 100 kbit/s", "arinc429_trigger", whole(packet(with(core.SerARINC, 100000)).Ticks), 10e-6, half},
		{"Manchester 1 Mbit/s", "manchester_trigger", whole(func() uint32 { p := with(core.SerManchester, 1000000); return PlanHardwareManchester(&p).BitTicks }()), 1e-6, half},
		{"MIL-STD-1553 1 Mbit/s", "mil1553_trigger", whole(func() uint32 { p := with(core.SerMIL1553, 1000000); return PlanHardwareMIL1553(&p).BitTicks }()), 1e-6, half},
		{"USB low speed 1.5 Mbit/s", "usbls_trigger", q8(func() uint32 { p := with(core.SerUSB, 1500000); return PlanHardwareUSBLS(&p).BitTicksQ8 }()), 1 / 1.5e6, half / 256},
		{"SENT 3 us", "sent_trigger", whole(PlanHardwareSENT(&sent).TickTicks), 3e-6, half},
		{"UART 115200 8N1", "uart_trigger", whole(func() uint32 { p := with(core.SerUART, 115200); return PlanHardwareUART(&p, false).BitTicks }()), 1 / 115200., half},
		{"UART 9600 7E1", "sample_bus", float64(PlanHardwareUART(&uart, true).Period16) * unit, 1 / 9600., unit},
		{"UART 25 MBd", "sample_bus", float64(PlanHardwareUART(&fastUART, true).Period16) * unit, 40e-9, unit},
		{"SPI 200 kHz, a gap of 1.5 clocks", "spi_trigger", whole(PlanHardwareSPI(&spi, false).GapTicks), 7.5e-6, half},
		{"SPI 200 kHz on the samples", "sample_bus", whole(PlanHardwareSPI(&spi, true).GapTicks), 7.5e-6, half},
	} {
		receiverClock(t, top, c.module, "halfclk")
		if math.Abs(c.got-c.want) > c.step*0.500001 {
			t.Errorf("%s: the receiver counts %.6g s, the setting is %.6g s", c.name, c.got, c.want)
		}
	}
	// the data line's read point: C2 is sampled phase after C1, so the
	// register holds a delay asked and the clock line's place on the data
	// line's samples
	const phase = decode.ChannelPhase16 / 16. * 1e-9
	for ch, lag := range []float64{-phase, phase} {
		p := with(core.SerSPI, 0)
		p.ChA, p.ChB, p.SPIClockHz, p.SPIDelayNs = ch, 1-ch, 20000000, 5
		if got := float64(PlanHardwareSPI(&p, true).Delay) * unit; math.Abs(got-lag-5e-9) > unit/2 {
			t.Errorf("clock on C%d: SPI's data read %.3g s after the edge, 5 ns asked", ch+1, got-lag)
		}
		if got := SPIDelayFPGA(5, ch); math.Abs(got-5) > unit*1e9/2 {
			t.Errorf("clock on C%d: the receiver said to read at %.3f ns, 5 asked", ch+1, got)
		}
		q := with(core.SerI2C, 0)
		q.ChA, q.ChB, q.Addr, q.RW = ch, 1-ch, -1, 2
		if got := PlanHardwareI2C(&q, true); !got.Samples || math.Abs(float64(got.Delay)*unit-lag) > unit/2 {
			t.Errorf("SCL on C%d: %+v, SDA is sampled %g s from it", ch+1, got, lag)
		}
	}
	// a bit no shorter than the receiver takes, at the fastest rate offered
	for _, rate := range []float64{1 / (2 * half), 1.01 / (2 * half)} {
		p := with(core.SerUART, int(rate))
		if u := PlanHardwareUART(&p, true); !u.Enabled || float64(u.Period16)*unit < 2*half {
			t.Errorf("UART at %.4g Bd: %+v", rate, u)
		}
	}
	p := with(core.SerUART, int(1.1/(2*half)))
	if PlanHardwareUART(&p, true).Enabled {
		t.Errorf("a UART bit under two receiver clocks was planned (%d Bd)", p.Baud)
	}
	spi.SPIClockHz = int(1.05 / half)
	if PlanHardwareSPI(&spi, true).Enabled {
		t.Errorf("an SPI clock past one edge a receiver clock was planned (%d Hz)", spi.SPIClockHz)
	}
}

// The symbol trigger's units and run table are in real time: a LIN bit, and
// the codes of a WS281x bit's high times.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestSymbolTriggerCountsTheUsersSeconds(t *testing.T) {
	_, half := rtlClocks(t)
	receiverClock(t, fpgaSource(t, "top.v"), "symbol_trigger", "halfclk")
	lin := symParams(core.SerLIN, 19200)
	if got := float64(PlanHardwareSymbol(&lin).UnitQ8) / 256 * half; math.Abs(got-1/19200.) > half/256 {
		t.Errorf("LIN at 19200 Bd: a unit of %.6g s, a bit is %.6g s", got, 1/19200.)
	}
	// a run's middle in seconds and its data code
	ws := symParams(core.SerWS281x, 800000)
	c := PlanHardwareSymbol(&ws)
	code := func(level bool, s float64) uint8 {
		n := math.Floor((s/half - 1) / float64(int(1)<<c.Prescale))
		i := 0
		for i+1 < len(SymMids) && SymMids[i+1] <= n {
			i++
		}
		if level {
			i |= 1024
		}
		return c.Table[i] & 15
	}
	if zero, one := code(true, 0.4e-6), code(true, 0.8e-6); zero == one {
		t.Errorf("WS281x: high for 0.4 us and for 0.8 us both read as code %d", zero)
	}
	if long, reset := code(false, 0.85e-6), code(false, 60e-6); long == reset {
		t.Errorf("WS281x: low for 0.85 us and for a reset of 60 us both read as code %d", long)
	}
}

// Pulse and slope limits count the user's seconds on the acquisition clock,
// and the triggers' own delays are the RTL's clocks.
// TRLC-LINKS: REQ-SDS-011
func TestQualifierCountsTheUsersSeconds(t *testing.T) {
	coreS, half := rtlClocks(t)
	top := fpgaSource(t, "top.v")
	receiverClock(t, top, "qual_trigger", "core")
	// fires is whether the FPGA takes a width of s seconds at the limits
	// (floor((W-1)/P) ticks; over the maximum after max+1)
	over := func(s, maxNs float64) bool {
		p, _, hi := QualTicks(0, maxNs)
		return math.Floor((math.Round(s/coreS)-1)/float64(p)) > float64(hi)
	}
	atLeast := func(s, minNs float64) bool {
		p, lo, _ := QualTicks(minNs, 0)
		return math.Floor((math.Round(s/coreS)-1)/float64(p)) >= float64(lo)
	}
	for _, limit := range []float64{100e-9, 1e-6, 64e-6, 1e-3, 0.5, 10} {
		slack := math.Max(0.02*limit, 1.5*coreS)
		if over(limit-slack, limit*1e9) || !over(limit+slack, limit*1e9) {
			t.Errorf("wider than %g s: a pulse of %g fires %v, one of %g fires %v", limit, limit-slack, over(limit-slack, limit*1e9), limit+slack, over(limit+slack, limit*1e9))
		}
		if atLeast(limit-slack, limit*1e9) || !atLeast(limit+slack, limit*1e9) {
			t.Errorf("at least %g s: a pulse of %g passes %v, one of %g passes %v", limit, limit-slack, atLeast(limit-slack, limit*1e9), limit+slack, atLeast(limit+slack, limit*1e9))
		}
	}
	if got := trigCapsOf(Caps{Qualifier: true}).Nodes[hal.NodePulse].MinS; math.Abs(got-coreS) > 1e-15 {
		t.Errorf("the shortest width offered is %g s, a clock is %g s", got, coreS)
	}
	near := func(what string, ns, clocks, clockS float64) {
		if math.Abs(ns*1e-9-clocks*clockS) > 1e-15 {
			t.Errorf("%s: %g ns, %g clocks of %g s", what, ns, clocks, clockS)
		}
	}
	near("a pulse's fire", sramcapture.QualFireNs, 3, coreS)
	near("a slope's fire", sramcapture.QualSlopeFireNs, 6, coreS)
	near("a zone's fire", sramcapture.ZoneFireNs, 7.5, coreS)
	near("a zone's clock", sramcapture.ZoneClockNs, 1, half)
	near("the UART match's lag on the samples", SampleUARTMatchLagS*1e9, 9+4, half)
}

// A zone drawn a time after the trigger is tested at that time, and the
// decision's delay is the FPGA's own.
// TRLC-LINKS: REQ-SDS-014
func TestZonesAreTestedAtTheUsersSeconds(t *testing.T) {
	coreS, half := rtlClocks(t)
	found(t, fpgaSource(t, "top.v"), `zones\(\.clk\((core)\),\.half\((halfclk)\)`)
	decide := number(t, found(t, fpgaSource(t, "zone_qual.v"), `DECIDE_CLOCKS=(\d+);`)[0])
	b, _, _ := newTestBoard("qualifier")
	src := hal.Source{Kind: hal.Analog}
	for _, w := range [][2]float64{{1e-6, 2e-6}, {-3e-6, -1e-6}, {100e-6, 5e-3}, {5e-3, 25e-3}} {
		z, delayS, why := b.PlanZones([]hal.Zone{{Source: src, FromS: w[0], ToS: w[1], Low: -1, High: 1}})
		if why != "" {
			t.Fatalf("%v: %s", w, why)
		}
		bucket := float64(z.Bucket) * half
		from, to := float64(z.Zones[0].Start)*bucket, float64(z.Zones[0].End)*bucket
		if from > w[0]+1e-15 || from < w[0]-bucket*1.0001 || to < w[1]-1e-15 || to > w[1]+bucket*1.0001 {
			t.Errorf("zone %v s is tested from %g to %g s", w, from, to)
		}
		if want := float64(z.Wait)*bucket + decide*half + 7.5*coreS; math.Abs(delayS-want) > 1e-12 {
			t.Errorf("zone %v s: the fire is placed %g s after the edge, the FPGA fires at %g s", w, delayS, want)
		}
	}
}

// The video trigger's line sync widths are counted at the acquisition
// clock's own rate.
// TRLC-LINKS: REQ-SDS-011
func TestVideoSyncWidthsAreForThisClock(t *testing.T) {
	top := fpgaSource(t, "top.v")
	mhz := number(t, found(t, top, `qual_trigger #\(\.CLK_MHZ\((\d+)\)\)`)[0])
	coreS, _ := rtlClocks(t)
	qual := fpgaSource(t, "qual_trigger.v")
	widths := func(mhz float64) (from, to, broad float64) { // seconds
		num, den := found(t, qual, `H_MIN=CLK_MHZ\*(\d+)/(\d+);`), 0.0
		den = number(t, num[1])
		return math.Floor(mhz*number(t, num[0])/den) * coreS,
			mhz * number(t, found(t, qual, `H_MAX=CLK_MHZ\*(\d+);`)[0]) * coreS,
			mhz * number(t, found(t, qual, `BROAD_MIN=CLK_MHZ\*(\d+);`)[0]) * coreS
	}
	// PAL's and NTSC's line sync is 4.7 us, an equalizing pulse 2.35 us, a
	// broad pulse 27.1 us at the least
	takes := func(mhz float64) bool {
		from, to, broad := widths(mhz)
		return 2.5e-6 < from && from < 4.5e-6 && 4.9e-6 < to && to < broad && broad < 27e-6
	}
	if !takes(mhz) {
		t.Error("the video trigger does not take a line sync of 4.7 us")
	}
}
