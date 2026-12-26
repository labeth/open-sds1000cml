// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"context"
	"errors"
	"testing"
	"time"

	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// roomBus is a worker's bus: it counts how often the ring's memory is taken and
// given back, and refuses it with err.
type roomBus struct {
	haltBus
	taken, given int
	err          error
}

// TRLC-LINKS: REQ-SDS-035
func (b *roomBus) HoldIsolatedStreamRing() error {
	if b.err == nil {
		b.taken++
	}
	return b.err
}

// TRLC-LINKS: REQ-SDS-035
func (b *roomBus) SetIsolatedStreamPump(on bool) (bool, error) {
	if !on {
		b.given++
	}
	return true, nil
}

// TRLC-LINKS: REQ-SDS-035
func (b *roomBus) Write(uint8, uint16, uint16) error { return nil }

// TRLC-LINKS: REQ-SDS-035
func (b *roomBus) BurstInto([]uint8, []uint8, int) {}

// TRLC-LINKS: REQ-SDS-035
func (b *roomBus) FastDrain() bool { return false }

// TRLC-LINKS: REQ-SDS-035
func (b *roomBus) PopWords(uint16, []uint16, int) {}

// TRLC-LINKS: REQ-SDS-035
func (b *roomBus) ReadIsolatedStream([]byte) (uint64, int, bool, error) { return 0, 0, true, nil }

// errShort is the system's word on a scope with 8 MB to spare.
var errShort = errors.New("a stream needs 11 MB of memory, and the scope has 8 MB to spare")

// roomStreams are the decoded streams over a board on bus b with the image loader
// images, their owner serving until the test ends.
// TRLC-LINKS: REQ-SDS-018
func roomStreams(t *testing.T, b *roomBus, images *loadRecorder) (*DecodedStreams, *acq.Board) {
	t.Helper()
	capture, err := sramcapture.New(b)
	if err != nil {
		t.Fatal(err)
	}
	board := acq.New(acq.Config{Memory: capture, Panel: b})
	board.SetImages(images)
	d := NewBoardStreams(board, b, t.Logf)
	d.Attach(&ownerRecorder{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			d.serviceDecodedRequests()
			time.Sleep(time.Millisecond)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return d, board
}

// refusedShort reports err is the refusal of a scope short of memory, which passes.
// TRLC-LINKS: REQ-SDS-018
func refusedShort(err error) bool {
	no, ok := hal.AsRefusal(err)
	return ok && no.Passes && no.Reason == errShort.Error()
}

// Every decoded stream is refused with the reason while the scope is short of the
// memory for one, those the FPGA decodes too, before anything is halted or
// loaded; with the memory back none is refused for it. (On the scope a
// Manchester stream started with 8.7 MB to spare, and the kernel ended the
// worker 19 s later.)
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035, REQ-SDS-240
func TestEveryDecodedStreamAsksForTheMemory(t *testing.T) {
	for name, p := range map[string]SerialParams{
		"UART, the FPGA's":       {Proto: core.SerUART, Baud: 115200},
		"Manchester, the FPGA's": {Proto: core.SerManchester, Baud: 1e6},
		"CAN, the FPGA's":        {Proto: core.SerCAN, Baud: 500e3},
		"LIN, in software":       {Proto: core.SerLIN, Baud: 19200},
		"DMX, in software":       {Proto: core.SerDMX, Baud: 250e3},
	} {
		t.Run(name, func(t *testing.T) {
			p.Threshold, p.HaveThr = 128, true
			images := &loadRecorder{}
			d, b := roomStreams(t, &roomBus{}, images)
			b.SetRoomLook(func() error { return errShort })
			if _, err := d.BeginDecodedStream(t.Context(), p, StreamManual, 0); !refusedShort(err) || len(images.loads) != 0 || d.soft != nil || d.decodedSession != nil {
				t.Fatalf("%v, loaded %v", err, images.loads)
			}
			if err := d.StreamSource().(interface{ StreamRoom() error }).StreamRoom(); !refusedShort(err) { //nolint:errcheck,forcetypeassert // the panel's own question
				t.Errorf("the panel is told %v", err)
			}
			b.SetRoomLook(func() error { return nil })
			_, err := d.BeginDecodedStream(t.Context(), p, StreamManual, 0)
			if soft := acq.SymbolProtocol(p.Proto); hal.Passes(err) || soft && (err != nil || d.soft == nil) {
				t.Errorf("the memory is back: %v, loaded %v", err, images.loads)
			}
		})
	}
}

// The system says there is room and the worker, asked for the ring, that there is not:
// the stream is refused with the worker's reason before what runs is halted and an
// image is loaded, and for the seconds that stands the panel, which asks each second,
// is told it without another try.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035, REQ-SDS-240
func TestASoftStreamTakesTheRingBeforeTheImage(t *testing.T) {
	images, bus := &loadRecorder{bits: true}, &roomBus{err: errors.New("bus worker: " + errShort.Error())}
	d, b := roomStreams(t, bus, images)
	b.SetRoomLook(func() error { return nil })
	p := SerialParams{Proto: core.SerDMX, Baud: 250e3, Threshold: 128, HaveThr: true}
	if _, err := d.BeginDecodedStream(t.Context(), p, StreamManual, 0); !refusedShort(err) || len(images.loads) != 0 {
		t.Fatalf("%v, loaded %v", err, images.loads)
	}
	if err := d.StreamSource().(interface{ StreamRoom() error }).StreamRoom(); !refusedShort(err) { //nolint:errcheck,forcetypeassert // the panel's own question
		t.Errorf("the panel is told %v", err)
	}
}

// A soft stream that ends before its first step gives the ring back.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035
func TestASoftStreamEndedAtOnceGivesTheRingBack(t *testing.T) {
	bus := &roomBus{}
	d, b := roomStreams(t, bus, &loadRecorder{bits: true})
	b.SetRoomLook(func() error { return nil })
	p := SerialParams{Proto: core.SerDMX, Baud: 250e3, Threshold: 128, HaveThr: true}
	id, err := d.BeginDecodedStream(t.Context(), p, StreamManual, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.EndDecodedCapture(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if bus.taken != 1 || bus.given != 1 {
		t.Errorf("the ring taken %d times, given back %d", bus.taken, bus.given)
	}
}

// A page's decoded capture is refused the same way, and the events' buffer is not
// made before events come.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-035
func TestAPagesDecodedCaptureAsksForTheMemory(t *testing.T) {
	images := &loadRecorder{}
	d, b := roomStreams(t, &roomBus{}, images)
	b.SetRoomLook(func() error { return errShort })
	cfg := sramcapture.Config{Normal: true, PostWords: 16, SPI: sramcapture.SPITriggerConfig{Enabled: true, GapTicks: 938, MSB: true}}
	if _, err := d.BeginDecodedCapture(t.Context(), cfg); !refusedShort(err) || len(images.loads) != 0 {
		t.Fatalf("%v, loaded %v", err, images.loads)
	}
	b.SetRoomLook(func() error { return nil })
	if _, err := d.BeginDecodedCapture(t.Context(), cfg); hal.Passes(err) {
		t.Errorf("the memory is back: %v", err)
	}
	if len(d.decodedBuffer) != 0 {
		t.Errorf("a buffer of %d events before the first came", len(d.decodedBuffer))
	}
}

// A software-decoded stream whose memory goes between its start and the ring's
// ends at once with the reason, which passes: it is not tried ten times, and
// nothing stays held.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035, REQ-SDS-240
func TestASoftStreamWithoutTheRingEnds(t *testing.T) {
	for _, ring := range []bool{false, true} {
		bus := &roomBus{err: errors.New("bus worker: " + errShort.Error())}
		capture, err := sramcapture.New(bus)
		if err != nil {
			t.Fatal(err)
		}
		b := acq.New(acq.Config{Memory: capture, Panel: bus})
		images := &loadRecorder{bits: true}
		b.SetImages(images)
		b.SetRoomLook(func() error { return nil })
		d := NewBoardStreams(b, bus, t.Logf)
		d.Attach(&ownerRecorder{})
		s := restingStream()
		s.setTiming(softPlan{log: 11})
		s.phase, s.ring, s.bits = softStreaming, ring, false
		s.id = sramcapture.RecordIdentity{Epoch: softEpochBase | 1, Record: 1}
		d.soft = s
		d.h.noteStreamLoss(0) // the next start loads the image again
		d.softStep()
		if s.phase != softDone || !refusedShort(s.err) || s.streaming || bus.taken != 0 || len(images.loads) != 0 {
			t.Fatalf("ring %v: phase %d, %v, taken %d", ring, s.phase, s.err, bus.taken)
		}
		if _, err := d.softStatus(s.id); !refusedShort(err) {
			t.Errorf("ring %v: the status says %v", ring, err)
		}
	}
}
