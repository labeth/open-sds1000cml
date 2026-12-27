// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"math"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
)

// couplingFrontEnd is a front end at 1 V/div with an offset, C1's
// coupling, V/div and offset as set.
type couplingFrontEnd struct {
	hal.FrontEnd
	cpl  *hal.Coupling
	vdiv *float64 // nil: 1 V/div and 2 V, as C2
	off  *float64
}

func (f couplingFrontEnd) Get(ch int) hal.Channel {
	c := hal.Channel{On: true, VoltsDiv: 1, OffsetV: 2, Probe: 1}
	if ch == 0 {
		c.Coupling = *f.cpl
		if f.vdiv != nil {
			c.VoltsDiv, c.OffsetV = *f.vdiv, *f.off
		}
	}
	return c
}

// meanFrame is a Main frame whose C1 codes average mean.
func meanFrame(mean uint8) *sample.Frame {
	f := RecordFrame(1000)
	for k := range f.Traces[0].Codes8 {
		f.Traces[0].Codes8[k] = mean - 10 + uint8(20*(k&1))
	}
	return f
}

// An AC-coupled channel's level is codes above the channel's mean, as the
// AC trace shows it: a 0 V level on C1 programs the fabric at C1's mean
// code, the frames state the same scale (the owner's placement finds the
// crossing where the fabric fired), and a mean that moved a whole code
// plans the trigger again at the next arm. A DC channel keeps its offset.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-096
func TestACLevelFollowsTheMean(t *testing.T) {
	b, _, _ := newTestBoard()
	cpl := hal.DC
	b.SetFrontEnd(couplingFrontEnd{cpl: &cpl})
	plan, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 1e-6})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Acquirer().Configure(plan); err != nil {
		t.Fatal(err)
	}
	spec := hal.TriggerSpec{Stages: []hal.TrigStage{{Node: hal.NodeEdge, Source: hal.Source{Kind: hal.Analog}, Levels: hal.Levels{High: 0, Slope: hal.Rising}}}}
	program := func() uint8 {
		t.Helper()
		if err := b.Trigger().Program(spec); err != nil {
			t.Fatal(err)
		}
		return b.Staged().TriggerLevel
	}
	b.noteMeans(meanFrame(100))
	dc := program()
	if want := uint8(sample.Mid8 + 2*CodesPerDiv); dc != want {
		t.Fatalf("DC: 0 V at code %d, want %d (the offset applied)", dc, want)
	}
	cpl = hal.AC
	if got := program(); got != 100 {
		t.Fatalf("AC: 0 V at code %d, want the mean 100", got)
	}
	if s := b.levelScale(0); s.Volts(100) != 0 || s.OffsetV != 0 {
		t.Fatalf("AC frames' scale %+v", s)
	}
	for range 30 {
		b.noteMeans(meanFrame(140))
	}
	if err := b.Acquirer().Arm(); err != nil {
		t.Fatal(err)
	}
	if got := b.Staged().TriggerLevel; got < 139 || got > 140 {
		t.Fatalf("the mean moved to 140: the armed level is code %d", got)
	}
}

// An AC-coupled channel's level stays on the signal when its V/div or its
// offset moves: the mean is the signal's volts, so the capture armed after
// the change has its level where the signal now is. NORMAL and SINGLE read no
// record to learn it from: a level left at the old code waited for ever.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-096
func TestACLevelStaysOnTheSignalAtANewScale(t *testing.T) {
	const dcV, ampV = 1.0, .25 // 0.5 Vpp on 1 V
	b, _, _ := newTestBoard()
	cpl, vdiv, off := hal.AC, .5, 0.
	b.SetFrontEnd(couplingFrontEnd{cpl: &cpl, vdiv: &vdiv, off: &off})
	plan, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 1e-6})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Acquirer().Configure(plan); err != nil {
		t.Fatal(err)
	}
	spec := hal.TriggerSpec{Sweep: hal.NormalSweep, Stages: []hal.TrigStage{{Node: hal.NodeEdge, Source: hal.Source{Kind: hal.Analog}, Levels: hal.Levels{High: 0, Slope: hal.Rising}}}}
	arm := func() uint8 {
		t.Helper()
		if err := b.Trigger().Program(spec); err != nil {
			t.Fatal(err)
		}
		if err := b.Acquirer().Arm(); err != nil {
			t.Fatal(err)
		}
		return b.Staged().TriggerLevel
	}
	// the signal's code of volts v as the front end stands
	code := func(v float64) float64 {
		return min(max(math.Round(sample.Mid8+(v+off)/vdiv*CodesPerDiv), 0), 255)
	}
	record := func() {
		f := RecordFrame(1000)
		for k := range f.Traces[0].Codes8 {
			f.Traces[0].Codes8[k] = uint8(code(dcV + ampV*float64(2*(k&1)-1)))
		}
		b.noteMeans(f)
	}
	arm()
	record()
	for _, c := range []struct{ vdiv, off float64 }{
		{.5, 0}, {1, 0}, {1, -2}, {.2, -1}, {2, 3}, {.5, .5}, {.5, 0},
	} {
		vdiv, off = c.vdiv, c.off
		lo, hi := code(dcV-ampV), code(dcV+ampV)
		if got := float64(arm()); got <= lo || got >= hi {
			t.Errorf("at %g V/div and an offset of %g V: the level is code %g, the signal is at %g to %g", vdiv, off, got, lo, hi)
		}
		if v := b.recordScale(0).Volts(code(dcV)); math.Abs(v) > vdiv/CodesPerDiv {
			t.Errorf("at %g V/div and an offset of %g V: the signal's mean is shown at %g V", vdiv, off, v)
		}
	}
	// off the screen, every record says less than is known already
	vdiv, off = .1, 0
	arm()
	for range 20 {
		record()
	}
	vdiv = 1
	if got := float64(arm()); got <= code(dcV-ampV) || got >= code(dcV+ampV) {
		t.Errorf("back on the screen: the level is code %g, the signal is at %g to %g", got, code(dcV-ampV), code(dcV+ampV))
	}
}

// A record of the one-channel mode teaches nothing of the channel that is
// off: its trace reads the screen's middle, or the shown channel's signal.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-096, REQ-SDS-293
func TestTheHiddenChannelKeepsItsMean(t *testing.T) {
	b, _ := quadBoard(0)
	fill := func(c1, c2 uint8) *sample.Frame {
		f := RecordFrame(1000)
		for k := range 1000 {
			f.Traces[0].Codes8[k], f.Traces[1].Codes8[k] = c1, c2
		}
		return f
	}
	b.noteMeans(fill(100, 180))
	b.armedPlan = hal.Plan{Request: hal.Request{Channels: []int{0}}, AcqDecim: 1, SampleS: 1e-9}
	b.rec.Quad = true
	for range 20 {
		b.noteMeans(fill(60, 60))
	}
	if z := b.acMean.zero; z[0] > 62 || z[1] != 180 {
		t.Fatalf("the means are codes %v, want C1's near 60 and C2's 180", z)
	}
}

// A new probe factor leaves an AC-coupled channel's level on the signal: its codes
// are the same, only the volts they stand for are ten times as many.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-096
func TestACLevelStaysOnTheSignalAtANewProbe(t *testing.T) {
	b, _, _ := newTestBoard()
	fe := &acProbeFE{vdiv: 1, probe: 1}
	b.SetFrontEnd(fe)
	spec := hal.TriggerSpec{Sweep: hal.NormalSweep, Stages: []hal.TrigStage{{Node: hal.NodeEdge, Source: hal.Source{Kind: hal.Analog}, Levels: hal.Levels{Slope: hal.Rising}}}}
	for _, probe := range []float64{1, 10, 100, 1} {
		fe.vdiv, fe.probe = probe, probe
		if probe == 1 {
			b.noteMeans(meanFrame(180))
		}
		if err := b.Trigger().Program(spec); err != nil {
			t.Fatal(err)
		}
		if got := b.Staged().TriggerLevel; got != 180 {
			t.Errorf("probe %gx: the level is code %d, the signal's mean is at 180", probe, got)
		}
	}
}

// acProbeFE is an AC-coupled front end at a V/div and a probe factor.
type acProbeFE struct {
	frontEnd
	vdiv, probe float64
}

func (f *acProbeFE) Get(int) hal.Channel {
	return hal.Channel{On: true, Coupling: hal.AC, VoltsDiv: f.vdiv, Probe: f.probe}
}
