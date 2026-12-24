// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// epochMemory is a capture whose fabric counts an epoch a start, from 0
// again after every image load; stuck keeps it where it is.
type epochMemory struct {
	*sramcapture.Capture
	images *loadRecorder
	loads  int
	epoch  uint32
	record uint32
	stuck  bool
}

// TRLC-LINKS: REQ-SDS-013
func (m *epochMemory) StartDecodedCapture(context.Context, sramcapture.Config) (*sramcapture.DecodedCapture, error) {
	if n := len(m.images.loads); n != m.loads && !m.stuck {
		m.loads, m.epoch = n, 0
	}
	m.epoch++
	m.record++
	if m.epoch == 0 || m.epoch >= sramcapture.EpochLimit {
		return nil, fmt.Errorf("%w %#x", sramcapture.ErrEpoch, m.epoch)
	}
	return &sramcapture.DecodedCapture{Identity: sramcapture.RecordIdentity{Epoch: m.epoch, Record: m.record}}, nil
}

// epochStreams are decoded streams over m's fabric at epoch, their owner served.
func epochStreams(t *testing.T, epoch uint32, stuck bool) (*DecodedStreams, *epochMemory) {
	t.Helper()
	capture, err := sramcapture.New(&haltBus{})
	if err != nil {
		t.Fatal(err)
	}
	m := &epochMemory{Capture: capture, images: &loadRecorder{}, epoch: epoch, stuck: stuck}
	b := acq.New(acq.Config{Memory: m})
	b.SetImages(m.images)
	d := NewBoardStreams(b, nil, t.Logf)
	d.Attach(&ownerRecorder{})
	stop := make(chan struct{})
	served := make(chan struct{})
	go func() {
		defer close(served)
		for {
			select {
			case job := <-d.decodedRequests:
				job.Serve()
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-served })
	return d, m
}

// Streams start, read and end whatever the fabric's epoch has come to: an
// impossible one costs one image load and the streams after it start at once.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestStreamStartsWhateverTheEpoch(t *testing.T) {
	cfg := sramcapture.Config{Normal: true, PostWords: 16, SPI: sramcapture.SPITriggerConfig{Enabled: true, GapTicks: 938, MSB: true}}
	for _, tc := range []struct {
		epoch uint32
		loads int
	}{{0, 0}, {sramcapture.EpochLimit - 5, 0}, {sramcapture.EpochLimit - 3, 1}, {sramcapture.EpochLimit - 1, 1}, {softEpochBase - 2, 1}, {softEpochBase, 1}, {0xfffff6ed, 1}, {0xffffffff, 1}} {
		t.Run(fmt.Sprintf("%#x", tc.epoch), func(t *testing.T) {
			d, m := epochStreams(t, tc.epoch, false)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			for i := range 4 {
				id, err := d.BeginDecodedCapture(ctx, cfg)
				if err != nil {
					t.Fatalf("start %d: %v", i, err)
				}
				if _, err := d.ReadDecodedBatch(ctx, id); err != nil {
					t.Fatalf("start %d, epoch %#x: read: %v", i, id.Epoch, err)
				}
				if err := d.EndDecodedCapture(ctx, id); err != nil {
					t.Fatalf("start %d: end: %v", i, err)
				}
			}
			if len(m.images.loads) != tc.loads {
				t.Errorf("image loads %v, want %d", m.images.loads, tc.loads)
			}
		})
	}
}

// An epoch the load does not cure fails the start once, saying so, and
// leaves no session open.
// TRLC-LINKS: REQ-SDS-013
func TestStreamStartGivesUpOnAStuckEpoch(t *testing.T) {
	d, m := epochStreams(t, 0xfffff6ed, true)
	_, err := d.BeginDecodedCapture(t.Context(), sramcapture.Config{Normal: true, PostWords: 16, SPI: sramcapture.SPITriggerConfig{Enabled: true, GapTicks: 938, MSB: true}})
	if !errors.Is(err, sramcapture.ErrEpoch) || len(m.images.loads) != 1 || d.decodedSession != nil {
		t.Fatalf("%v, loads %v, session %v", err, m.images.loads, d.decodedSession)
	}
}

// A software stream's identity is the running one's only: a fabric session
// whose epoch looks like a software stream's is read as the fabric's.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestSoftStreamIsNamedByItsIdentity(t *testing.T) {
	d, _ := epochStreams(t, 0, false)
	id := sramcapture.RecordIdentity{Epoch: softEpochBase | 5, Record: 9}
	d.decodedSession = &sramcapture.DecodedCapture{Identity: id}
	if d.softFor(id) {
		t.Error("a fabric session taken for a software stream")
	}
	if _, err := d.ReadDecodedBatch(t.Context(), id); err != nil {
		t.Error(err)
	}
	d.decodedSession, d.soft = nil, &softStream{id: id}
	if !d.softFor(id) || d.softFor(sramcapture.RecordIdentity{Epoch: softEpochBase | 6, Record: 9}) {
		t.Error("the running software stream is not told by its identity")
	}
}
