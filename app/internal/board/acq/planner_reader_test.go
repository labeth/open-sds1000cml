// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"errors"
	"testing"

	"github.com/labeth/open-dso-core/hal"
)

// planTdivs is the timebase ladder from 1 us/div on, where a screen may be more
// than a reader takes.
var planTdivs = []float64{1e-6, 2e-6, 5e-6, 10e-6, 20e-6, 50e-6, 100e-6, 200e-6, 500e-6, 1e-3, 2e-3, 5e-3, 10e-3, 20e-3, 50e-3, 100e-3, 1, 50}

// planTriggers is a trigger of every type the scope has.
// TRLC-LINKS: REQ-SDS-011
func planTriggers() map[string]*hal.TriggerSpec {
	of := func(change func(*hal.TrigStage)) *hal.TriggerSpec {
		s := hal.TrigStage{Node: hal.NodeEdge, Source: hal.Source{Kind: hal.Analog}, Levels: hal.Levels{Slope: hal.Rising}}
		change(&s)
		return &hal.TriggerSpec{Stages: []hal.TrigStage{s}}
	}
	node := func(n hal.TrigNode) *hal.TriggerSpec {
		return of(func(s *hal.TrigStage) { s.Node, s.Qual = n, &hal.Qualifier{} })
	}
	return map[string]*hal.TriggerSpec{
		"not said": nil,
		"edge":     of(func(*hal.TrigStage) {}),
		"either":   of(func(s *hal.TrigStage) { s.Levels.Slope = hal.Either }),
		"pulse":    node(hal.NodePulse),
		"slope":    node(hal.NodeSlope),
		"video":    of(func(s *hal.TrigStage) { s.Node, s.Video = hal.NodeVideo, &hal.Video{Standard: "pal", AnyLine: true} }),
		"zone":     of(func(s *hal.TrigStage) { s.Zones = []hal.Zone{{Source: s.Source, ToS: 1e-6, High: 1}} }),
		"bus":      node(hal.NodeProtocol),
		"symbol":   node(hal.NodeSymbol),
		"sequence": node(hal.NodeSequence),
		"frame":    node(hal.NodeFrameStart),
	}
}

// What a reader asks of a record (a spectrum, a bus search, AUTO) never costs the
// scope its captures: in every mode, with every trigger, at every timebase, the plan
// with a reader is one that is captured where that without a reader is, and what is
// refused is refused with a reason, of a mode whose normal records are captured. A
// record of peak detect that holds every sample keeps them, and holds what the reader
// takes.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-011
func TestPlanWithEveryReader(t *testing.T) {
	b := readerBoard(t)
	captured := func(r hal.Request) (hal.Plan, error) {
		p, err := b.Planner().Plan(r)
		if err != nil {
			return p, err
		}
		_, err = planConfig(p)
		return p, err
	}
	modes := map[string]hal.Request{
		"normal": {Mode: hal.Normal}, "average": {Mode: hal.Average}, "enhanced resolution": {Mode: hal.HighRes},
		"precision": {Mode: hal.HighRes, PrecisionHz: 1e6}, "peak detect": {Mode: hal.PeakDetect},
	}
	for mode, asked := range modes {
		for trig, spec := range planTriggers() {
			for _, tdiv := range planTdivs {
				r := asked
				r.Channels, r.TimePerDivS, r.PretrigFrac, r.Trigger = []int{0, 1}, tdiv, .5, spec
				own, ownErr := captured(r)
				for _, reads := range []int{0, 8192, 16384, 32768} {
					r.ScreenSamples = reads
					p, err := captured(r)
					if (err == nil) != (ownErr == nil) {
						t.Errorf("%s, %s, %g s/div, a reader of %d: %v; without it: %v", mode, trig, tdiv, reads, err, ownErr)
						continue
					}
					if err != nil {
						if no, ok := errors.AsType[*hal.Refusal](err); !ok || no.Feature != hal.ModeRefusal || no.Reason == "" {
							t.Errorf("%s, %s, %g s/div: refused as %v", mode, trig, tdiv, err)
						}
						normal := r
						normal.Mode = hal.Normal
						if _, err := captured(normal); err != nil {
							t.Errorf("%s, %g s/div, a reader of %d: no normal record in its place: %v", trig, tdiv, reads, err)
						}
						continue
					}
					if r.Mode == hal.PeakDetect && (p.AcqDecim != own.AcqDecim || p.Content != own.Content) {
						t.Errorf("peak detect, %s, %g s/div, a reader of %d: records %v decimated by %d, without it %v by %d",
							trig, tdiv, reads, p.Content, p.AcqDecim, own.Content, own.AcqDecim)
					}
				}
			}
		}
	}
}

// readerBoard is a board that has every record: the stream of peak detect too.
// TRLC-LINKS: REQ-SDS-010
func readerBoard(t *testing.T) *Board {
	t.Helper()
	b, _, _, _ := newPeakBoard(t)
	return b
}
