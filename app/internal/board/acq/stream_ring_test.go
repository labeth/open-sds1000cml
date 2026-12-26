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
	pumpErr error // of the pump switched on
}

// TRLC-LINKS: REQ-SDS-035
func (b *holdingBus) HoldIsolatedStreamRing() error { b.held = b.started(); return b.err }

// TRLC-LINKS: REQ-SDS-035
func (b *holdingBus) SetIsolatedStreamPump(on bool) (bool, error) {
	b.pump = append(b.pump, on)
	if on {
		return true, b.pumpErr
	}
	return true, nil
}

// TRLC-LINKS: REQ-SDS-035
func (b *holdingBus) ReadIsolatedStream([]byte) (uint64, int, bool, error) { return 0, 0, true, nil }

// The ring's memory is asked for before the stream starts, and a scope without it
// starts none; the stream that ends gives it back.
// TRLC-LINKS: REQ-SDS-035
func TestTheRingIsTakenBeforeTheStream(t *testing.T) {
	for _, short := range []error{nil, errors.New("bus worker: a stream needs 11 MB of memory")} {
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
		why := ""
		if no, ok := hal.AsRefusal(err); ok && hal.Passes(err) {
			why = "bus worker: " + no.Reason
		}
		if (short == nil) != (err == nil) || short != nil && why != short.Error() || h.held != 0 || (short != nil) != (len(m.started) == 0) {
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

// SOUND's stream is refused as the others are while the scope is short of the
// memory: with the reason, before the worker is asked and the image is loaded; it
// starts when the memory is back.
// TRLC-LINKS: REQ-SDS-035, REQ-SDS-265
func TestSoundWithoutTheRing(t *testing.T) {
	b, m, _ := newDrumBoard(t)
	h := &holdingBus{Bus: b.panel.bus, held: -1, started: func() int { return len(m.started) }}
	b.panel.bus = h
	short := errors.New("a stream needs 11 MB of memory, and the scope has 8 MB to spare")
	b.SetRoomLook(func() error { return short })
	if plan, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 1e-3, Mode: hal.Stream, Need: []hal.Feature{{Name: FeatureSound}}}); err != nil {
		t.Fatal(err)
	} else if err := b.Acquirer().Configure(plan); err != nil {
		t.Fatal(err)
	}
	st, _ := b.Streamer()
	spec := hal.StreamSpec{Payload: hal.PayloadCodes, Channels: []int{0, 1}}
	err := st.Start(spec)
	if no, ok := hal.AsRefusal(err); !ok || !no.Passes || no.Reason != short.Error() || h.held != -1 || len(m.started) != 0 {
		t.Fatalf("%v, held at %d, %d streams", err, h.held, len(m.started))
	}
	b.SetRoomLook(func() error { return nil })
	if err := st.Start(spec); err != nil || len(m.started) != 1 {
		t.Fatalf("the memory is back: %v, %d streams", err, len(m.started))
	}
	b.SetRoomLook(func() error { return short })
	b.pkRoom.heldLook = func() error { return nil }
	if err := b.StreamRoom(); err != nil {
		t.Errorf("the memory it holds itself counts as short: %v", err)
	}
	b.pkRoom.heldLook = func() error { return short }
	if err := b.StreamRoom(); !hal.Passes(err) {
		t.Errorf("too little even with the ring's: %v", err)
	}
	if err := st.Stop(); err != nil {
		t.Fatal(err)
	}
	if b.StreamRoom() == nil {
		t.Error("the ring counts as held after the stream's end")
	}
}

// A stream whose pump does not start gives the ring's memory back.
// TRLC-LINKS: REQ-SDS-035
func TestTheRingIsGivenBackWhenThePumpDoesNotStart(t *testing.T) {
	for _, start := range []func(*Board) error{
		func(b *Board) error {
			return (*streamerFacet)(b).Start(hal.StreamSpec{Payload: hal.PayloadCodes, Channels: []int{0, 1}})
		},
		func(b *Board) error {
			return b.peakStart(hal.StreamSpec{Payload: hal.PayloadChunks, Channels: []int{0, 1}})
		},
	} {
		b, dm, _ := newDrumBoard(t)
		b.mem = &peakOnDrum{drumMem: dm}
		h := &holdingBus{Bus: b.panel.bus, pumpErr: errors.New("no real-time priority"), started: func() int { return 0 }}
		b.panel.bus = h
		if plan, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: 1e-3, Mode: hal.Stream, Need: []hal.Feature{{Name: FeatureSound}}}); err != nil {
			t.Fatal(err)
		} else if err := b.Acquirer().Configure(plan); err != nil {
			t.Fatal(err)
		}
		if err := start(b); !errors.Is(err, h.pumpErr) {
			t.Fatalf("started: %v", err)
		}
		if n := len(h.pump); h.pump[n-1] || b.pkRoom.held.Load() {
			t.Errorf("the pump was told %v, held %v", h.pump, b.pkRoom.held.Load())
		}
	}
}
