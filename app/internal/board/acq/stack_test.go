// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/superres"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// stackMem is a fabric whose stacking session fails at its start.
type stackMem struct {
	*fakeMem
	begun int
}

func (m *stackMem) StackBegin(sramcapture.StackConfig) (int, error) {
	m.begun++
	return 0, errors.New("no stacker answers")
}
func (m *stackMem) SupportsPanel() (bool, error) { return false, nil }
func (m *stackMem) RestartEncode() error         { return nil }
func (m *stackMem) Snapshot(context.Context) ([10]uint8, error) {
	return [10]uint8{}, nil
}

// stackSwitcher is the switcher with the stacking image built in.
type stackSwitcher struct{ switcher }

func (s *stackSwitcher) HasStack() bool { return true }

// A stacking session is refused without the stacking image or with a
// record count out of range, and always ends on the general image, even
// when the session fails.
// TRLC-LINKS: REQ-SDS-141
func TestFPGAStackSession(t *testing.T) {
	b, fm, _ := newTestBoard()
	m := &stackMem{fakeMem: fm}
	b.mem = m
	b.panel.bus = nil
	req := superres.StackRequest{Records: 2, Stack: sramcapture.StackConfig{Bins: 1024}}
	b.SetImages(&switcher{})
	if _, err := b.StackSession(context.Background(), sramcapture.Config{}, req); err == nil {
		t.Fatal("stacked without the stacking image")
	}
	sw := &stackSwitcher{}
	b.SetImages(sw)
	if _, err := b.StackSession(context.Background(), sramcapture.Config{}, superres.StackRequest{}); err == nil {
		t.Fatal("stacked no records")
	}
	_, err := b.StackSession(context.Background(), sramcapture.Config{}, req)
	if err == nil || m.begun != 1 || sw.loaded != "general" || b.imageLoaded != ImageGeneral || m.halted != 3 {
		t.Fatalf("a failed session: err %v, begun %d, image %q, halts %d", err, m.begun, sw.loaded, m.halted)
	}
}

// A stack of more bins than the scope has the memory for is refused in words before
// anything is halted or loaded; the largest the page and the panel ask for is taken.
// TRLC-LINKS: REQ-SDS-141
func TestFPGAStackIsBoundedByTheMemory(t *testing.T) {
	for _, capBins := range []int{0, 163840} {
		for bins, taken := range map[int]bool{-1: false, 0: false, 32768: true, 163840: false, 1 << 20: false, 1<<31 - 1: false} {
			b, fm, _ := newTestBoard()
			m, sw := &stackMem{fakeMem: fm}, &stackSwitcher{}
			b.mem, b.panel.bus = m, nil
			b.SetImages(sw)
			if capBins > 0 {
				b.SetProfile(hal.Profile{Budget: hal.Budget{DepthCaps: map[string]int{"superres_bins": capBins}}})
			}
			_, err := b.StackSession(context.Background(), sramcapture.Config{}, superres.StackRequest{Records: 1, Stack: sramcapture.StackConfig{Bins: bins}})
			if err == nil || (m.begun != 0) != taken || (m.halted != 0) != taken || (sw.loaded != "") != taken {
				t.Errorf("cap %d, %d bins: %v; begun %d, halted %d, image %q", capBins, bins, err, m.begun, m.halted, sw.loaded)
			}
			if !taken && !strings.Contains(err.Error(), "bins") {
				t.Errorf("%d bins are refused with %q", bins, err)
			}
		}
	}
}

// callsFront is a front end that notes its one-channel routing.
type callsFront struct {
	frontEnd
	calls *[]string
}

// TRLC-LINKS: REQ-SDS-293
func (f callsFront) SetQuad(on bool, _ int) {
	*f.calls = append(*f.calls, fmt.Sprintf("one channel %v", on))
}

// callsSwitcher notes the images it loads.
type callsSwitcher struct {
	stackSwitcher
	calls *[]string
}

// TRLC-LINKS: REQ-SDS-141
func (s *callsSwitcher) LoadStack() error { *s.calls = append(*s.calls, "stack image"); return nil }

// TRLC-LINKS: REQ-SDS-005
func (s *callsSwitcher) LoadGeneral() error { *s.calls = append(*s.calls, "general image"); return nil }

// A stacking session switches the one-channel routing off and starts the converters
// after both its image loads, as every other image load does.
// TRLC-LINKS: REQ-SDS-141, REQ-SDS-231, REQ-SDS-293
func TestFPGAStackLoadsItsImagesAsAnyOther(t *testing.T) {
	b, fm, _ := newTestBoard()
	b.mem, b.panel.bus = &stackMem{fakeMem: fm}, nil
	var calls []string
	b.SetFrontEnd(callsFront{calls: &calls})
	b.SetImages(&callsSwitcher{calls: &calls})
	b.SetConverterPort(ConverterPort{
		Snapshot: func(context.Context) ([10]uint8, error) { return [10]uint8{}, nil },
		Restart:  func() error { calls = append(calls, "converters"); return nil },
	})
	if _, err := b.StackSession(context.Background(), sramcapture.Config{}, superres.StackRequest{Records: 2, Stack: sramcapture.StackConfig{Bins: 1024}}); err == nil {
		t.Fatal("the fake stacks")
	}
	if want := []string{"one channel false", "stack image", "converters", "general image", "converters"}; !slices.Equal(calls, want) {
		t.Errorf("%q, want %q", calls, want)
	}
}
