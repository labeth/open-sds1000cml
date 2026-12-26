// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"math"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
)

// A stopped record of one channel is read again for the enhanced resolution
// after the trigger was moved to the other channel, of which the record holds
// nothing: the capture loop ended on it, and the scope started again.
// TRLC-LINKS: REQ-SDS-006, REQ-SDS-011, REQ-SDS-293
func TestAStoppedRecordWithTheTriggerMovedToTheOtherChannel(t *testing.T) {
	r := newRecordRig(t, steady)
	for off := range 2 {
		on := 1 - off
		n := r.seq()
		r.set(func(s *instrument.State) {
			s.TimeDivS, s.DelayS = 100e-6, 0
			s.Channels[on].On, s.Channels[off].On = true, false
			s.Trigger.Active().Stages[0].Source.Index = on
		})
		r.after(n, "frame of one channel", func(f *sample.Frame) bool { return f.Depth == 2<<20 && f.Traces[off].Unread })
		r.stop()
		at, trig := 0.0, false
		r.Frames.WithFrame(func(f *sample.Frame) { at, trig = f.TriggerAt, f.Status.Triggered })
		n = r.seq()
		r.set(func(s *instrument.State) {
			s.Channels[off].On = true
			st := &s.Trigger.Active().Stages[0]
			st.Source.Index, st.Levels.High = off, .5
			s.Mode, s.EresLen = hal.HighRes, 16
		})
		r.after(n, "the record filtered", func(f *sample.Frame) bool {
			if !strings.Contains(f.Cond.Filter, "ERES") {
				return false
			}
			if f.Status.Triggered != trig || f.TriggerAt != at || len(f.Codes8(on)) != 2<<20 {
				t.Errorf("C%d off: triggered %v at %g, was %v at %g, %d samples", off+1, f.Status.Triggered, f.TriggerAt, trig, at, len(f.Codes8(on)))
			}
			return true
		})
		r.set(func(s *instrument.State) { s.Mode = hal.Normal })
		r.run()
	}
}

// A stopped record read again after the trigger's level was moved keeps the
// trigger it was captured with: its time zero went to the new level's crossing.
// TRLC-LINKS: REQ-SDS-006, REQ-SDS-011
func TestAStoppedRecordReadAgainKeepsItsTrigger(t *testing.T) {
	r := newRecordRig(t, func(_ uint32, ns float64) float64 { return 50 * math.Sin(2*math.Pi*ns/100) })
	n := r.seq()
	r.set(func(s *instrument.State) {
		s.TimeDivS, s.DelayS = 1e-6, 0
		s.Channels[0].On, s.Channels[1].On = true, true
		s.Trigger.Active().Stages[0].Levels.High = 0
	})
	r.after(n, "live picture", func(f *sample.Frame) bool { return f.Snapshot.TdivS == 1e-6 && f.Status.Triggered })
	r.stop()
	at := 0.0
	r.Frames.WithFrame(func(f *sample.Frame) { at = f.TriggerAt })
	n = r.seq()
	r.set(func(s *instrument.State) {
		s.Trigger.Active().Stages[0].Levels.High = 6 * s.Channels[0].VoltsDiv / 25 // six codes, about a sample
		s.Mode, s.EresLen = hal.HighRes, 16
	})
	r.after(n, "the record filtered", func(f *sample.Frame) bool {
		if !strings.Contains(f.Cond.Filter, "ERES") {
			return false
		}
		if !f.Status.Triggered || f.TriggerAt != at {
			t.Errorf("triggered %v at %g, was at %g", f.Status.Triggered, f.TriggerAt, at)
		}
		return true
	})
}
