// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// A decoded stream of any kind whose reader is gone ends by itself and the scope
// captures again; one that is read, in any way, stays.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018, REQ-SDS-240
func TestNoStreamOutlivesItsReader(t *testing.T) {
	id := sramcapture.RecordIdentity{Epoch: softEpochBase | 1, Record: 1}
	hard := sramcapture.RecordIdentity{Epoch: 7, Record: 1}
	for name, c := range map[string]struct {
		id  sramcapture.RecordIdentity
		set func(*DecodedStreams)
	}{
		"the FPGA's":            {hard, func(d *DecodedStreams) { d.decodedSession = &sramcapture.DecodedCapture{Identity: hard} }},
		"gap-free in software":  {id, func(d *DecodedStreams) { d.soft = &softStream{id: id, gapFree: true} }},
		"captures in software":  {id, func(d *DecodedStreams) { d.soft = &softStream{id: id} }},
		"its record waited for": {id, func(d *DecodedStreams) { d.soft = &softStream{id: id, phase: softRecordWait} }},
		"ended, not fetched":    {id, func(d *DecodedStreams) { d.soft = &softStream{id: id, phase: softDone, err: errors.New("lost")} }},
		"a page decodes":        {id, func(d *DecodedStreams) { d.soft = &softStream{id: id, gapFree: true, client: true} }},
	} {
		t.Run(name, func(t *testing.T) {
			e, o := webSession(t, false, decodedOrphanAfter+time.Second)
			e.decodedSession = nil
			c.set(e)
			if s := e.soft; s != nil {
				s.decoder, _ = core.LookupSerialDecoder(core.SerDMX)
			}
			ctx, cancel := context.WithCancel(t.Context())
			read := make(chan error, 1)
			go func() {
				_, _, err := e.ReadDecodedLines(ctx, c.id, 0, false)
				read <- err
			}()
			for done := false; !done; {
				e.serviceDecodedRequests()
				select {
				case err := <-read:
					if done = true; err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Millisecond):
				}
			}
			cancel()
			o.SetRunning(false)
			if e.expireDecoded(); !e.Active() {
				t.Fatal("ended although it was read just now")
			}
			e.decodedContact = time.Now().Add(-decodedOrphanAfter - time.Second)
			if e.expireDecoded(); e.Active() || !o.running.Load() {
				t.Fatalf("nobody reads it: active %v, running %v", e.Active(), o.running.Load())
			}
		})
	}
}

// lateLoad is an image loader whose load outlasts the caller's patience.
type lateLoad struct {
	loadRecorder
	gone func()
}

// TRLC-LINKS: REQ-SDS-035
func (l *lateLoad) LoadStream() error { l.gone(); return l.loadRecorder.LoadStream() }

// A software stream whose caller gave up while its image was loading does not start.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-240
func TestAStreamNobodyWaitsForDoesNotStart(t *testing.T) {
	d, b := reloadStreams(t, &loadRecorder{})
	d.Attach(&ownerRecorder{})
	b.SetRoomLook(func() error { return nil })
	ctx, cancel := context.WithCancel(t.Context())
	images := &lateLoad{loadRecorder{bits: true}, cancel}
	b.SetImages(images)
	done := make(chan error, 1)
	go func() {
		_, err := d.BeginDecodedStream(ctx, SerialParams{Proto: core.SerDMX, Baud: 250e3, Threshold: 128, HaveThr: true}, StreamManual, 0)
		done <- err
	}()
	for len(images.loads) == 0 {
		d.serviceDecodedRequests()
		time.Sleep(time.Millisecond)
	}
	if err := <-done; !errors.Is(err, context.Canceled) || d.Active() {
		t.Fatalf("%v, active %v", err, d.Active())
	}
}

// The owner's pass waits a little while a decoded capture runs in any mode: without
// the line mode and with no service of its own it asked the worker without a pause.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-001
func TestADecodedCapturePassWaits(t *testing.T) {
	for _, lines := range []bool{false, true} {
		d, _ := reloadStreams(t, &loadRecorder{})
		h, ok := d.h.(*boardHost)
		if !ok {
			t.Fatal("no board host")
		}
		c := &handClock{now: time.Unix(1000, 0)}
		h.clk = c.clock()
		d.decodedSession, d.decodedLines = &sramcapture.DecodedCapture{}, lines
		at := c.now
		if d.decodedIdle(); !c.now.After(at) {
			t.Errorf("lines %v: no wait", lines)
		}
	}
}

// served runs call, a client's, with the owner's passes beside it.
// TRLC-LINKS: REQ-SDS-013
func served(d *DecodedStreams, call func() error) error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	for {
		d.serviceDecodedRequests()
		select {
		case err := <-done:
			return err
		case <-time.After(time.Millisecond):
		}
	}
}

// A read of the raw words of a capture that is no longer there takes no memory.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-001
func TestAStaleRawReadTakesNoMemory(t *testing.T) {
	d, _ := webSession(t, true, 0)
	id := d.decodedSession.Identity
	id.Record++
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := served(d, func() error {
		_, err := d.RecallDecodedRecord(t.Context(), id, 0, sramcapture.Words)
		return err
	}); err == nil {
		t.Fatal("taken")
	}
	runtime.ReadMemStats(&after)
	got := after.TotalAlloc - before.TotalAlloc
	if got > 100000 {
		t.Errorf("%d bytes for a refused read", got)
	}
}

// A second web capture that does not start leaves none behind: the first has ended, and
// the status says no page has the acquisition.
// TRLC-LINKS: REQ-SDS-013
func TestAWebCaptureThatFailsToStartLeavesNone(t *testing.T) {
	d, _ := webSession(t, true, 0)
	d.stats.DecodedWeb = true
	cfg := sramcapture.Config{Source: sramcapture.ADC, PreWords: 512, PostWords: 512, Normal: true, UART: sramcapture.UARTTriggerConfig{Enabled: true, BitTicks: 1085, Bits: 8}}
	if err := served(d, func() error { _, err := d.BeginDecodedCapture(t.Context(), cfg); return err }); err == nil {
		t.Fatal("it started")
	} else {
		t.Log(err)
	}
	if d.decodedSession != nil || d.decodedWeb || d.stats.DecodedWeb {
		t.Errorf("session %v, web %v, status %v", d.decodedSession != nil, d.decodedWeb, d.stats.DecodedWeb)
	}
}
