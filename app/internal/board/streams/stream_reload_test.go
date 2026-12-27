// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"context"
	"slices"
	"testing"
	"time"

	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// loadRecorder is the board's image loader recording what it loads; it has
// the stream image, and the digital stream image when bits says so.
type loadRecorder struct {
	loads []string
	bits  bool
}

func (f *loadRecorder) load(name string) error { f.loads = append(f.loads, name); return nil }

// TRLC-LINKS: REQ-SDS-141
func (f *loadRecorder) LoadStack() error { return f.load("stack") }

// TRLC-LINKS: REQ-SDS-005
func (f *loadRecorder) LoadGeneral() error { return f.load("general") }

// TRLC-LINKS: REQ-SDS-013
func (f *loadRecorder) LoadPacket() error { return f.load("packet") }

// TRLC-LINKS: REQ-SDS-013
func (f *loadRecorder) LoadLine() error { return f.load("line") }

// TRLC-LINKS: REQ-SDS-013
func (f *loadRecorder) LoadFrame() error { return f.load("frame") }

// TRLC-LINKS: REQ-SDS-035
func (f *loadRecorder) LoadStream() error { return f.load("stream") }

// TRLC-LINKS: REQ-SDS-011
func (f *loadRecorder) LoadQualify() error { return f.load("qualify") }

// TRLC-LINKS: REQ-SDS-229
func (f *loadRecorder) LoadFast() error { return f.load("fast") }

// TRLC-LINKS: REQ-SDS-035
func (f *loadRecorder) LoadBits() error { return f.load("bits") }

// TRLC-LINKS: REQ-SDS-141
func (f *loadRecorder) HasStack() bool { return false }

// TRLC-LINKS: REQ-SDS-013
func (f *loadRecorder) HasPacket() bool { return true }

// TRLC-LINKS: REQ-SDS-013
func (f *loadRecorder) HasLine() bool { return true }

// TRLC-LINKS: REQ-SDS-013
func (f *loadRecorder) HasFrame() bool { return true }

// TRLC-LINKS: REQ-SDS-035
func (f *loadRecorder) HasStream() bool { return true }

// TRLC-LINKS: REQ-SDS-011
func (f *loadRecorder) HasQualify() bool { return true }

// TRLC-LINKS: REQ-SDS-229
func (f *loadRecorder) HasFast() bool { return true }

// TRLC-LINKS: REQ-SDS-035
func (f *loadRecorder) HasBits() bool { return f.bits }

// reloadStreams are the decoded streams over a board with the image loader
// images, its memory answering a halt.
func reloadStreams(t *testing.T, images *loadRecorder) (*DecodedStreams, *acq.Board) {
	t.Helper()
	capture, err := sramcapture.New(&haltBus{})
	if err != nil {
		t.Fatal(err)
	}
	b := acq.New(acq.Config{Memory: capture})
	b.SetImages(images)
	return NewBoardStreams(b, nil, t.Logf), b
}

// A stream that faults before its first word leaves the stream image
// faulting every new stream at once until the image is loaded again: the
// next stream of any kind (roll, decoded, audio) loads it first; a loss
// later in a stream does not.
// TRLC-LINKS: REQ-SDS-035
func TestStreamFaultAtStartReloadsTheImage(t *testing.T) {
	images := &loadRecorder{}
	e, b := reloadStreams(t, images)
	e.h.noteStreamLoss(123456)
	if err := e.h.freshStreamImage(acq.ImageStream); err != nil || slices.Contains(images.loads, "stream") {
		t.Fatalf("a loss mid-stream reloaded: %v %v", err, images.loads)
	}
	e.h.noteStreamLoss(0)
	if err := e.h.freshStreamImage(acq.ImageStream); err != nil || !slices.Contains(images.loads, "stream") || b.LoadedImage() != acq.ImageStream {
		t.Fatalf("a fault at the first word: %v loads %v image %q", err, images.loads, b.LoadedImage())
	}
	n := len(images.loads)
	if err := e.h.freshStreamImage(acq.ImageStream); err != nil || len(images.loads) != n {
		t.Fatalf("reloaded twice: %v", images.loads)
	}
}

// A decoded stream of digital words that faulted at its first word reloads
// the digital stream image, not the stream image: the stream image's peak
// words decode as digital words to noise.
// TRLC-LINKS: REQ-SDS-035
func TestStreamFaultReloadsTheStreamsOwnImage(t *testing.T) {
	images := &loadRecorder{bits: true}
	e, b := reloadStreams(t, images)
	e.h.noteStreamLoss(0)
	if err := e.h.freshStreamImage(acq.ImageBits); err != nil || !slices.Equal(images.loads, []string{"bits"}) || b.LoadedImage() != acq.ImageBits {
		t.Fatalf("digital stream fault: %v loads %v image %q", err, images.loads, b.LoadedImage())
	}
}

// primedBus is a fabric halted while its record's start waited for samples that no
// longer come: it is not ready until its image is loaded again.
type primedBus struct {
	haltBus
	images *loadRecorder
	from   int // the loads there were when it locked up
}

// TRLC-LINKS: REQ-SDS-005, REQ-SDS-035
func (b *primedBus) Read(p uint8, s uint16) (uint16, error) {
	v, err := b.haltBus.Read(p, s)
	if s == 1 && len(b.images.loads) == b.from {
		v &^= 4
	}
	return v, err
}

// A fabric a halt locked up (a history ring stopped just after its start) refuses no
// stream: the image is loaded again, whatever is started next, and the next halt is
// taken.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-035
func TestALockedFabricTakesTheNextStream(t *testing.T) {
	for _, image := range []string{acq.ImageBits, acq.ImageStream} {
		for name, start := range map[string]func(*DecodedStreams) error{
			"after a loss": func(d *DecodedStreams) error { d.h.noteStreamLoss(0); return d.h.freshStreamImage(image) },
			"a software stream": func(d *DecodedStreams) error {
				d.decodedRequests = make(chan core.OwnerJob, 1)
				return served(d, func() error {
					_, err := d.beginSoftStream(t.Context(), SerialParams{Proto: core.SerDMX, Baud: 250000, HaveThr: true, Threshold: 128}, StreamManual, 0)
					return err
				})
			},
			"a decoded capture": func(d *DecodedStreams) error {
				d.decodedRequests = make(chan core.OwnerJob, 1)
				err := served(d, func() error { // the fake streams nothing: it gets past the halt
					_, err := d.BeginDecodedCapture(t.Context(), sramcapture.Config{Normal: true, PostWords: 16, SPI: sramcapture.SPITriggerConfig{Enabled: true, GapTicks: 938, MSB: true}})
					return err
				})
				t.Logf("started: %v", err)
				return nil
			},
		} {
			images := &loadRecorder{bits: true}
			bus := &primedBus{images: images, from: -1}
			capture, err := sramcapture.New(bus)
			if err != nil {
				t.Fatal(err)
			}
			b := acq.New(acq.Config{Memory: capture})
			b.SetImages(images)
			d := NewBoardStreams(b, nil, t.Logf)
			if err := b.LoadImage(image); err != nil {
				t.Fatal(err)
			}
			bus.from = len(images.loads)
			if err := start(d); err != nil {
				t.Errorf("%s, %s: %v", image, name, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			if err := b.Memory().Halt(ctx); err != nil {
				t.Errorf("%s, %s: the fabric is still locked: %v", image, name, err)
			}
			cancel()
		}
	}
}
