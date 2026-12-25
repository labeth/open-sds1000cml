package acq

import (
	"context"
	"errors"
	"testing"
)

// failingLoader is a loader whose loads fail while bad.
type failingLoader struct {
	switcher
	bad bool
}

func (s *failingLoader) LoadGeneral() error {
	if s.bad {
		return errors.New("the FPGA took no configuration")
	}
	return s.switcher.LoadGeneral()
}

func (s *failingLoader) LoadQualify() error {
	if s.bad {
		return errors.New("the FPGA took no configuration")
	}
	return s.switcher.LoadQualify()
}

// stuckMem is a fabric whose halts fail while left is above zero.
type stuckMem struct {
	*drumMem
	left int
}

func (m *stuckMem) Halt(ctx context.Context) error {
	if m.left--; m.left >= 0 {
		return errors.New("no answer")
	}
	return m.drumMem.Halt(ctx)
}

// After a load that failed the board claims no image, so the core finds one
// due again, and a converter recovery loads the general one; an image that
// loads is the one in use.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-231
func TestAFailedLoadLeavesNoImage(t *testing.T) {
	b, _, _ := newDrumBoard(t)
	sw := &failingLoader{bad: true}
	b.SetImages(sw)
	im, _ := b.Images()
	if im.Load(context.Background(), []string{"qualify"}) == nil || im.Load(context.Background(), nil) == nil {
		t.Fatal("loads that failed report none")
	}
	if c := im.Current(); len(c.Features) != 0 || c.Name != "none" {
		t.Fatalf("after two failed loads the image in use is %q with %v", c.Name, c.Features)
	}
	sw.bad = false
	if err := b.LoadImage(b.LoadedImage()); err != nil || sw.loaded != "general" {
		t.Fatalf("loading again what is loaded: %v, image %q", err, sw.loaded)
	}
	if c := im.Current(); len(c.Features) != 1 || c.Features[0] != "general" {
		t.Fatalf("the image in use is %q with %v", c.Name, c.Features)
	}
}

// A fabric that does not halt gets its image all the same: the load is what
// brings it back.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-231
func TestALoadDoesNotNeedTheHalt(t *testing.T) {
	for _, fails := range []int{1, 100} {
		b, dm, _ := newDrumBoard(t)
		b.mem = &stuckMem{drumMem: dm, left: fails}
		sw := &failingLoader{}
		b.SetImages(sw)
		im, _ := b.Images()
		if err := im.Load(context.Background(), []string{"qualify"}); err != nil || sw.loaded != "qualify" {
			t.Errorf("%d failed halts: %v, image %q", fails, err, sw.loaded)
		}
	}
}
