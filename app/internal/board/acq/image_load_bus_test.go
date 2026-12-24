// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// busyBus is a fabric that notes an access while it is being configured.
type busyBus struct{ loading, touched atomic.Bool }

// TRLC-LINKS: REQ-SDS-005
func (b *busyBus) note() { b.touched.Store(b.touched.Load() || b.loading.Load()) }

// TRLC-LINKS: REQ-SDS-005, REQ-SDS-022
func (b *busyBus) Read(_ uint8, s uint16) (uint16, error) {
	b.note()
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
func (b *busyBus) RawWrite(uint16, uint16) error { b.note(); return nil }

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
