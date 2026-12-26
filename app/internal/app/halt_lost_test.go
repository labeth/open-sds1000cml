// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// lostHalts is a fabric that refuses an arm while a capture runs, sees no trigger
// while quiet, and loses the next halts.
type lostHalts struct {
	*sram
	runs  bool // owner only
	quiet atomic.Bool
	lose  atomic.Int32
	lost  atomic.Int32
}

func (m *lostHalts) Arm(ctx context.Context, c sramcapture.Config) error {
	if m.runs {
		return sramcapture.ErrRuns
	}
	m.runs = true
	return m.sram.Arm(ctx, c)
}

func (m *lostHalts) Poll() (sramcapture.Metadata, error) {
	x, err := m.sram.Poll()
	if m.runs && m.quiet.Load() {
		x.Frozen, x.Ready, x.Triggered, x.Running = false, false, false, true
	}
	m.runs = m.runs && !x.Frozen
	return x, err
}

func (m *lostHalts) Status() (sramcapture.Metadata, error) { return m.Poll() }

func (m *lostHalts) Halt(ctx context.Context) error {
	if m.runs && m.lose.Load() > 0 {
		m.lose.Add(-1)
		m.lost.Add(1)
		return context.DeadlineExceeded
	}
	m.runs = false
	return m.sram.Halt(ctx)
}

func (m *lostHalts) Configure(load func() error) error {
	m.runs = false
	m.lose.Store(0)
	return m.sram.Configure(load)
}

// A setting changed while a capture waits for its trigger, whose halt is lost:
// captures go on at the new setting, without the supervisor.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-005
func TestCapturesGoOnAfterALostHalt(t *testing.T) {
	for _, lose := range []int32{1, 1000} {
		m := &lostHalts{sram: &sram{signal: func(_ uint32, ns float64) float64 {
			if ns < 0 {
				return -40
			}
			return 40
		}}}
		r := rigOn(t, m, nullBus{}, rigImages{m: m.sram})
		r.run()
		r.set(func(s *instrument.State) { s.Sweep = hal.NormalSweep })
		m.quiet.Store(true)
		time.Sleep(50 * time.Millisecond) // a capture waits
		m.lose.Store(lose)
		r.set(func(s *instrument.State) { s.TimeDivS = 5e-6 })
		for end := time.Now().Add(5 * time.Second); m.lost.Load() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("no halt was lost")
			}
		}
		m.quiet.Store(false)
		from, n := time.Now(), r.seq()
		for r.seq() <= n+2 {
			if time.Since(from) > 5*time.Second {
				t.Fatalf("%d halts lost: no picture in 5 s", lose)
			}
			time.Sleep(time.Millisecond)
		}
		r.after(n, "picture at the new time/div", func(f *sample.Frame) bool { return f.Snapshot.TdivS == 5e-6 })
	}
}
