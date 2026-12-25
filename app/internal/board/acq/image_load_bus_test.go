// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// busyBus is a fabric that notes an access while it is being configured.
// After a load it answers garbage for asleep reads.
type busyBus struct {
	loading, touched atomic.Bool
	asleep           atomic.Int32
	writes           atomic.Int32 // made while it answers garbage
}

// TRLC-LINKS: REQ-SDS-005
func (b *busyBus) note() { b.touched.Store(b.touched.Load() || b.loading.Load()) }

// TRLC-LINKS: REQ-SDS-005, REQ-SDS-022
func (b *busyBus) Read(_ uint8, s uint16) (uint16, error) {
	b.note()
	if b.asleep.Load() > 0 {
		b.asleep.Add(-1)
		return s, nil // an open bus reads the address
	}
	switch s {
	case 0:
		return sramcapture.FabricID, nil
	case 13:
		return 10, nil
	case 14:
		return sramcapture.QualifiedMapID, nil
	case 31:
		return 0x5041, nil
	}
	return 0, nil
}

// TRLC-LINKS: REQ-SDS-005
func (b *busyBus) RawWrite(uint16, uint16) error {
	b.note()
	if b.asleep.Load() > 0 {
		b.writes.Add(1)
	}
	return nil
}

// slowImages is a loader whose general image takes a while; its others are
// ImageSwitcher's own.
type slowImages struct {
	ImageSwitcher
	bus     *busyBus
	started chan struct{}
}

// TRLC-LINKS: REQ-SDS-005
func (s *slowImages) LoadGeneral() error {
	s.bus.loading.Store(true)
	close(s.started)
	time.Sleep(100 * time.Millisecond)
	s.bus.loading.Store(false)
	return nil
}

// The panel's poll waits while an image loads: the fabric sees no access
// between the load's first word and its last.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-022
func TestNothingTouchesTheBusWhileAnImageLoads(t *testing.T) {
	bus := &busyBus{}
	capture, err := sramcapture.New(bus)
	if err != nil {
		t.Fatal(err)
	}
	b := New(Config{Memory: capture})
	images := &slowImages{bus: bus, started: make(chan struct{})}
	b.SetImages(images)
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		<-images.started
		_, _ = b.ReadMatrix()
	}()
	if err := b.LoadImage(ImageGeneral); err != nil {
		t.Fatal(err)
	}
	<-polled
	if bus.touched.Load() {
		t.Error("the panel's poll was on the bus during the load")
	}
}

// wakingImages is a loader whose fabric answers garbage after each load for
// some reads, one number of them a load.
type wakingImages struct {
	ImageSwitcher
	bus   *busyBus
	reads []int32
	loads int
}

// TRLC-LINKS: REQ-SDS-005
func (s *wakingImages) LoadGeneral() error {
	s.bus.asleep.Store(s.reads[min(s.loads, len(s.reads)-1)])
	s.loads++
	return nil
}

// A loaded image is used once it answers with its identity: the garbage read
// before that reaches nobody and nothing is written meanwhile. One that never
// answers is loaded once more, and then is an error.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-022
func TestALoadedImageIsUsedOnceItAnswers(t *testing.T) {
	for _, x := range []struct {
		name  string
		reads []int32
		loads int
		ok    bool
	}{
		{"at once", []int32{0}, 1, true},
		{"after some reads", []int32{41}, 1, true},
		{"after the second load", []int32{1 << 30, 7}, 2, true},
		{"never", []int32{1 << 30}, 2, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bus := &busyBus{}
				capture, err := sramcapture.New(bus)
				if err != nil {
					t.Fatal(err)
				}
				b := New(Config{Memory: capture})
				images := &wakingImages{bus: bus, reads: x.reads}
				b.SetImages(images)
				err = b.LoadImage(ImageGeneral)
				if (err == nil) != x.ok || images.loads != x.loads {
					t.Fatalf("%v after %d loads", err, images.loads)
				}
				if x.ok && bus.asleep.Load() > 0 || bus.writes.Load() > 0 {
					t.Errorf("used while it answers garbage: %d reads left, %d writes", bus.asleep.Load(), bus.writes.Load())
				}
				if !x.ok {
					return
				}
				if _, ok := b.ReadMatrix(); ok {
					t.Error("the panel's first frames after a load are used")
				}
			})
		})
	}
}
