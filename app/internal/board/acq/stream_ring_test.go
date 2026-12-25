// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"errors"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000cml/app/internal/bus"
)

// holdingBus is a worker's bus: it notes when the ring's memory is asked for.
type holdingBus struct {
	bus.Bus
	started func() int
	held    int // the streams started when it was asked for; -1: never
	pump    []bool
	err     error
}

// TRLC-LINKS: REQ-SDS-035
func (b *holdingBus) HoldIsolatedStreamRing() error { b.held = b.started(); return b.err }

// TRLC-LINKS: REQ-SDS-035
func (b *holdingBus) SetIsolatedStreamPump(on bool) (bool, error) {
	b.pump = append(b.pump, on)
	return true, nil
}

// TRLC-LINKS: REQ-SDS-035
func (b *holdingBus) ReadIsolatedStream([]byte) (uint64, int, bool, error) { return 0, 0, true, nil }

// The ring's memory is asked for before the stream starts, and a scope without it
// starts none; the stream that ends gives it back.
// TRLC-LINKS: REQ-SDS-035
func TestTheRingIsTakenBeforeTheStream(t *testing.T) {
	for _, short := range []error{nil, errors.New("a stream needs 11 MB of memory")} {
		b, m, _ := newDrumBoard(t)
		h := &holdingBus{Bus: b.panel.bus, held: -1, err: short, started: func() int { return len(m.started) }}
		b.panel.bus = h
		if plan, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 1e-3, Mode: hal.Stream, Need: []hal.Feature{{Name: FeatureSound}}}); err != nil {
			t.Fatal(err)
		} else if err := b.Acquirer().Configure(plan); err != nil {
			t.Fatal(err)
		}
		st, _ := b.Streamer()
		err := st.Start(hal.StreamSpec{Payload: hal.PayloadCodes, Channels: []int{0, 1}})
		if !errors.Is(err, short) || h.held != 0 || (short != nil) != (len(m.started) == 0) {
			t.Fatalf("%v: %v, held at %d, %d streams", short, err, h.held, len(m.started))
		}
		if short != nil {
			continue
		}
		if err := st.Stop(); err != nil {
			t.Fatal(err)
		}
		if len(h.pump) != 2 || h.pump[1] {
			t.Errorf("the pump was told %v", h.pump)
		}
	}
}
