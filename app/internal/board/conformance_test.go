package board_test

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/conformance"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000-board/lcd"
	"github.com/labeth/open-sds1000-board/settings"
	scope "github.com/labeth/open-sds1000cml/app"
	"github.com/labeth/open-sds1000cml/app/internal/board"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	"github.com/labeth/open-sds1000cml/app/internal/bus"
	cmlpanel "github.com/labeth/open-sds1000cml/app/internal/panel"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// fabric is the SRAM capture fabric with a mid-scale signal on its inputs:
// a capture freezes a few polls after its arm once the trigger fires, which
// a level code inside the signal's swing does, an AUTO (not Normal)
// capture does by itself, and a forced one does at once. Its records hold
// the signal's codes.
type fabric struct {
	acq.Memory
	mu     sync.Mutex
	armed  sramcapture.Config
	polls  int
	forced bool
	seq    uint32
}

// The signal's swing in codes: a square between them.
const lowCode, highCode = 78, 178

func (f *fabric) Arm(_ context.Context, c sramcapture.Config) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed, f.polls, f.forced = c, 0, false
	f.seq++
	return nil
}

func (f *fabric) fires() bool {
	l := f.armed.TriggerLevel
	return l > lowCode && l < highCode
}

func (f *fabric) meta() sramcapture.Metadata {
	words := f.armed.PreWords + f.armed.PostWords
	m := sramcapture.Metadata{
		Frozen: true, Ready: true, Triggered: f.fires() && !f.forced, Length: words, TriggerIndex: f.armed.PreWords,
		SamplesPerWord: 2, RecordID: f.seq, EventEpoch: 1, HasRecordIdentity: true, Revision: 10,
	}
	if f.armed.DecimationLog2 != 0 { // a word a sample, with the filter's fraction
		m.SamplesPerWord, m.FractionBits, m.Decimation = 1, 8, 1<<f.armed.DecimationLog2
	}
	return m
}

func (f *fabric) Poll() (sramcapture.Metadata, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	if f.polls >= 3 && (f.forced || f.fires() || !f.armed.Normal) {
		return f.meta(), nil
	}
	return sramcapture.Metadata{Running: true, Triggered: f.polls > 1 && f.fires()}, nil
}

func (f *fabric) Status() (sramcapture.Metadata, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.meta(), nil
}

func (f *fabric) Force(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forced = true
	return nil
}

func (f *fabric) Halt(context.Context) error { return nil }
func (f *fabric) SetSpanHook(func(int, int)) {}

// sampleOf is the code of channel ch's sample i of a record: a square of 64
// samples a level, C2's the other way up, with a glitch of one sample above
// it in every thousand.
func sampleOf(ch, i int) uint8 {
	switch {
	case i%1000 == 500+ch:
		return highCode + 20
	case (i/64+ch)%2 == 1:
		return highCode
	default:
		return lowCode
	}
}

// read writes r as the fabric does: raw words, two 8-bit samples of each
// channel or one Q8.8 sample, or a bucket's minima and then its maxima.
func (f *fabric) read(r sramcapture.RecordRead) (int64, error) {
	f.mu.Lock()
	m := f.meta()
	f.mu.Unlock()
	per, buf := int(m.SamplesPerWord), []byte(nil)
	pair := func(a, b uint8) {
		if m.FractionBits == 8 {
			buf = append(buf, 0, a, 0, b)
			return
		}
		buf = append(buf, a, b)
	}
	if uint64(r.Offset)+uint64(r.Count)*uint64(max(r.Bucket, 1)) > uint64(m.Length) {
		return 0, fmt.Errorf("a read of %d+%d /%d past the record's %d words", r.Offset, r.Count, r.Bucket, m.Length)
	}
	if r.Bucket == 0 {
		for i := int(r.Offset) * per; i < int(r.Offset+r.Count)*per; i++ {
			pair(sampleOf(0, i), sampleOf(1, i))
		}
	} else {
		for b := range r.Count {
			from := int(r.Offset+b*r.Bucket) * per
			lo, hi := [2]uint8{255, 255}, [2]uint8{}
			for i := from; i < from+int(r.Bucket)*per; i++ {
				for ch := range 2 {
					lo[ch], hi[ch] = min(lo[ch], sampleOf(ch, i)), max(hi[ch], sampleOf(ch, i))
				}
			}
			pair(lo[0], lo[1])
			pair(hi[0], hi[1])
		}
	}
	n, err := r.Dst.Write(buf)
	return int64(n), err
}

func (f *fabric) Recall(_ context.Context, offset, count uint32, dst io.Writer) (int64, error) {
	return f.read(sramcapture.RecordRead{Offset: offset, Count: count, Dst: dst})
}

func (f *fabric) RecallForward(_ context.Context, offset, count uint32, dst io.Writer) (int64, error) {
	return f.read(sramcapture.RecordRead{Offset: offset, Count: count, Dst: dst})
}

func (f *fabric) RecallReadsOf(_ context.Context, _ sramcapture.Metadata, reads ...sramcapture.RecordRead) error {
	for _, r := range reads {
		if _, err := f.read(r); err != nil {
			return err
		}
	}
	return nil
}

func (f *fabric) SupportsUART() (bool, error)                 { return false, nil }
func (f *fabric) SupportsSampleUART() (bool, error)           { return false, nil }
func (f *fabric) SupportsI2C() (bool, error)                  { return false, nil }
func (f *fabric) SupportsSampleI2C() (bool, error)            { return false, nil }
func (f *fabric) SupportsSPI() (bool, error)                  { return false, nil }
func (f *fabric) SupportsSampleSPI() (bool, error)            { return false, nil }
func (f *fabric) SupportsSENT() (bool, error)                 { return false, nil }
func (f *fabric) SupportsUSBLS() (bool, error)                { return false, nil }
func (f *fabric) SupportsMIL1553() (bool, error)              { return false, nil }
func (f *fabric) SupportsManchester() (bool, error)           { return false, nil }
func (f *fabric) SupportsSequence() (bool, error)             { return false, nil }
func (f *fabric) SequenceOnly() (bool, error)                 { return false, nil }
func (f *fabric) SupportsEnvelope() (bool, error)             { return true, nil }
func (f *fabric) SupportsQualifier() (bool, error)            { return false, nil }
func (f *fabric) SupportsSymbol() (bool, error)               { return false, nil }
func (f *fabric) SupportsPanel() (bool, error)                { return false, nil }
func (f *fabric) SupportsDecodedCapture() (bool, error)       { return false, nil }
func (f *fabric) PacketProtocols() (uint16, error)            { return 0, nil }
func (f *fabric) RawOnly() (bool, error)                      { return false, nil }
func (f *fabric) BoxDecimation() (bool, error)                { return false, nil }
func (f *fabric) PickDecimation() (bool, error)               { return false, nil }
func (f *fabric) PickOnAsking() (bool, error)                 { return false, nil }
func (f *fabric) SymbolMatches() (uint16, error)              { return 0, nil }
func (f *fabric) EnvelopeDiagnostics() (int, string)          { return 0, "" }
func (f *fabric) StreamMarksSupported() bool                  { return false }
func (f *fabric) StreamMarksAverages() bool                   { return false }
func (f *fabric) StreamRingSupported() bool                   { return false }
func (f *fabric) Locked(fn func())                            { fn() }
func (f *fabric) Configure(load func() error) error           { return load() }
func (f *fabric) Snapshot(context.Context) ([10]uint8, error) { return [10]uint8{}, nil }

// spi is the front end's SPI with nothing on it.
type spi struct{}

func (spi) WriteRelay(uint32) error      { return nil }
func (spi) WriteGain(uint8, uint8) error { return nil }

// plane is the CS3 plane: lamps and DACs, written nowhere.
type plane struct{ bus.Bus }

func (plane) Write(uint8, uint16, uint16) error { return nil }

// matrix is the key matrix with no key down.
type matrix struct{}

func (matrix) ReadMatrix() ([5]uint16, bool) { return [5]uint16{}, true }
func (matrix) SetLEDs(uint16)                {}

// images is the image switcher of a unit that has only the general image
// on its stick.
type images struct{}

func (images) LoadStack() error   { return nil }
func (images) LoadGeneral() error { return nil }
func (images) LoadPacket() error  { return nil }
func (images) LoadLine() error    { return nil }
func (images) LoadFrame() error   { return nil }
func (images) LoadStream() error  { return nil }
func (images) LoadQualify() error { return nil }
func (images) LoadFast() error    { return nil }
func (images) HasStack() bool     { return false }
func (images) HasPacket() bool    { return false }
func (images) HasLine() bool      { return false }
func (images) HasFrame() bool     { return false }
func (images) HasStream() bool    { return false }
func (images) HasQualify() bool   { return false }
func (images) HasFast() bool      { return false }

// cmlBoard is the SDS1000CML+'s board as its main composes it, over the
// fabric and front-end fakes: the scope's profile, the analog front end,
// the trigger levels, the panel input and the settings store.
func cmlBoard(t *testing.T) *acq.Board {
	t.Helper()
	p, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	b := acq.New(acq.Config{Memory: &fabric{}, Panel: plane{}})
	fe := analog.New(spi{}, func(time.Duration) {}, nil)
	for ch := range 2 {
		if err := fe.SetVdiv(ch, 8); err != nil {
			t.Fatal(err)
		}
	}
	b.SetProfile(p)
	b.SetFrontEnd(fe)
	b.SetLevelGrid(board.New(nil, fe).TrigLevelGrid)
	b.SetDevices(lcd.NewDisplay(p.Display), cmlpanel.NewInput(matrix{}, -1, t.Logf), settings.Storage{Dir: t.TempDir(), Cal: hal.CalSource{Source: "defaults", Valid: true}})
	b.SetImages(images{})
	b.ProbeImage(t.Logf)
	return b
}

// The SDS1000CML+'s board keeps the HAL contract over its fabric and front
// end fakes.
// TRLC-LINKS: REQ-SDS-001
func TestHALConformance(t *testing.T) {
	b := cmlBoard(t)
	conformance.Run(t, b, conformance.Options{CommitArms: b.CommitArms})
}
