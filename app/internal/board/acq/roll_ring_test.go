// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// StartStream starts the drum of peak words.
// TRLC-LINKS: REQ-SDS-035
func (m *peakOnDrum) StartStream(_ context.Context, cfg sramcapture.Config, _, _ bool, _ sramcapture.StreamPace) error {
	m.starts++
	return m.err
}

// peakOnDrum is a drum whose streams are counted, and fail with err.
type peakOnDrum struct {
	*drumMem
	starts int
	err    error
}

// The roll stream without the memory for its ring: the plan is the chunks and says
// why, the stream image is not loaded for it, and the stream is planned again once
// the memory is back. While a stream runs, the ring it holds is no shortage.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-010, REQ-SDS-035
func TestRollStreamWithoutTheRing(t *testing.T) {
	b, dm, p, sw := newPeakBoard(t)
	m := &peakOnDrum{drumMem: dm}
	b.mem = m
	now := time.Unix(100, 0)
	b.SetLog(nil, func() time.Time { return now })
	b.SetSleep(func(time.Duration) {})
	b.SetRollStream(true)
	b.pkRoom.at.Store(0)
	req := hal.Request{Channels: []int{0, 1}, TimePerDivS: 100e-3, Mode: hal.RollMode}
	planned := func() hal.Plan {
		t.Helper()
		plan, err := b.Planner().Plan(req)
		if err != nil {
			t.Fatal(err)
		}
		if streams := plan.Content.Has(sample.PeakPairs); streams != (plan.Instead == nil) {
			t.Fatalf("a stream %v, and why not: %v", streams, plan.Instead)
		}
		return plan
	}
	start := func(plan hal.Plan) error {
		t.Helper()
		if err := b.Acquirer().Configure(plan); err != nil {
			t.Fatal(err)
		}
		st, _ := b.Streamer()
		return st.Start(hal.StreamSpec{Payload: hal.PayloadChunks, Channels: []int{0, 1}})
	}
	stop := func() {
		t.Helper()
		st, _ := b.Streamer()
		if err := st.Stop(); err != nil {
			t.Fatal(err)
		}
	}
	short := errors.New("a stream needs 11 MB of memory, and the scope has 8 MB to spare")
	b.pkRoom.look = func() error { return short }
	if plan := planned(); plan.Instead == nil || !strings.HasPrefix(plan.Instead.Reason, short.Error()) {
		t.Fatalf("known to be short: %v", plan.Instead)
	}
	// the memory goes between the plan and the start
	b.pkRoom.look = func() error { return nil }
	now = now.Add(2 * peakRoomEvery)
	plan := planned()
	if plan.Instead != nil {
		t.Fatal(plan.Instead)
	}
	p.err = errors.New("bus worker: " + short.Error())
	err := start(plan)
	if no, ok := hal.AsRefusal(err); !ok || no.Reason != short.Error() || sw.loaded != "" || m.starts != 0 {
		t.Fatalf("refused with %v, image %q loaded, %d streams", err, sw.loaded, m.starts)
	}
	if plan = planned(); plan.Instead == nil || !strings.HasPrefix(plan.Instead.Reason, short.Error()) {
		t.Fatalf("after the refusal: %v", plan.Instead)
	}
	if err := start(plan); err != nil || sw.loaded != "" {
		t.Fatalf("the chunks: %v, image %q loaded", err, sw.loaded)
	}
	stop()
	p.err = nil
	now = now.Add(ringShortFor + peakRoomEvery)
	if plan = planned(); plan.Instead != nil {
		t.Fatalf("the memory is back: %v", plan.Instead)
	}
	if err := start(plan); err != nil || sw.loaded != "stream" || m.starts != 1 {
		t.Fatalf("%v, image %q, %d streams", err, sw.loaded, m.starts)
	}
	b.pkRoom.look = func() error { return short } // the stream itself has it
	now = now.Add(2 * peakRoomEvery)
	if plan = planned(); plan.Instead != nil {
		t.Errorf("while it streams: %v", plan.Instead)
	}
	stop()
	now = now.Add(2 * peakRoomEvery)
	if plan = planned(); plan.Instead == nil {
		t.Error("the ring counts as held after the stream's end")
	}
	if n := len(p.pump); n == 0 || p.pump[n-1] {
		t.Errorf("the pump was told %v: the ring is not given back", p.pump)
	}
}

// Chunks after a stream are captured on the general image, and a stream that does
// not start gives its ring back.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-010, REQ-SDS-035
func TestRollStreamThatDoesNotStart(t *testing.T) {
	b, dm, p, sw := newPeakBoard(t)
	m := &peakOnDrum{drumMem: dm, err: errors.New("the drum does not start")}
	b.mem = m
	b.SetSleep(func(time.Duration) {})
	b.SetRollStream(true)
	req := hal.Request{Channels: []int{0, 1}, TimePerDivS: 100e-3, Mode: hal.RollMode}
	plan, err := b.Planner().Plan(req)
	if err != nil {
		t.Fatal(err)
	} else if err := b.Acquirer().Configure(plan); err != nil {
		t.Fatal(err)
	}
	st, _ := b.Streamer()
	spec := hal.StreamSpec{Payload: hal.PayloadChunks, Channels: []int{0, 1}}
	if err := st.Start(spec); !errors.Is(err, m.err) || len(p.pump) != 1 || p.pump[0] || b.pkRoom.held.Load() {
		t.Fatalf("%v, the pump was told %v, held %v", err, p.pump, b.pkRoom.held.Load())
	}
	im, _ := b.Images()
	ch, ok := im.(hal.ImageChooser)
	if !ok || sw.loaded != "stream" {
		t.Fatalf("image %q", sw.loaded)
	}
	if got := ch.Choose(slopeOn(0, hal.Rising), false); len(got) != 1 || got[0] != FeatureOf(ImageGeneral) {
		t.Errorf("the captures after it run on %v", got)
	}
	b.SetRollStream(false)
	if plan, err = b.Planner().Plan(req); err != nil {
		t.Fatal(err)
	} else if err := b.Acquirer().Configure(plan); err != nil {
		t.Fatal(err)
	} else if err := st.Start(spec); err != nil || sw.loaded != "general" {
		t.Errorf("the chunks: %v on image %q", err, sw.loaded)
	}
}
