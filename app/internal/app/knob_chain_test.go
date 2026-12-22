// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	cmlpanel "github.com/labeth/open-sds1000cml/app/internal/panel"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// knobFabric is the fabric's panel scan alone, CH1 V/div turned by hand.
type knobFabric struct {
	acq.Memory
	mu    sync.Mutex
	count uint8
	irq   int // the key interrupt: a pipe's write end
}

// TRLC-LINKS: REQ-SDS-022
func (f *knobFabric) SupportsPanel() (bool, error) { return true, nil }

// TRLC-LINKS: REQ-SDS-022
func (f *knobFabric) ReadPanel() (sramcapture.PanelFrame, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	phase := [4]uint16{3, 2, 0, 1}[f.count&3] // rest 11, then 10, 00, 01 counting up
	return sramcapture.PanelFrame{
		Words: [4]uint16{0xffff, 0xffff, 0xfffc | phase, 0xffff},
		Knobs: [4]uint16{0, 0, uint16(f.count), 0},
	}, nil
}

// click turns the knob one click (dir ±1), four phases ms apart.
// TRLC-LINKS: REQ-SDS-022
func (f *knobFabric) click(dir int, phase time.Duration) {
	for range 4 {
		f.mu.Lock()
		f.count += uint8(dir) //nolint:gosec // G115: the fabric's counter wraps
		f.mu.Unlock()
		_, _ = syscall.Write(f.irq, []byte{1})
		time.Sleep(phase)
	}
}

// Every click of the CH1 V/div encoder moves the V/div one step, slow and
// fast and turned back at once: the board's read, the panel's loop, the UI
// model and the front end together, on the key interrupt as on the scope:
// the 40 ms read between interrupts takes counts too and must keep them.
// TRLC-LINKS: REQ-SDS-022, REQ-SDS-135, REQ-SDS-015
func TestEveryEncoderClickReachesTheFrontEnd(t *testing.T) {
	r := modelRig(t)
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(p[0]); _ = syscall.Close(p[1]) }()
	f := &knobFabric{irq: p[1]}
	b := acq.New(acq.Config{Panel: nullBus{}, Memory: f})
	in := cmlpanel.NewInput(boardMatrix{b}, p[0], t.Logf)
	stop := make(chan struct{})
	defer close(stop)
	go in.Run(stop)
	go r.pc.Run(stop, in)
	time.Sleep(100 * time.Millisecond)
	if err := r.afe.SetVdivV(0, 1); err != nil {
		t.Fatal(err)
	}
	pos := func() int {
		for i, s := range r.afe.Ladder(0) {
			if s.VoltsDiv == r.afe.VdivV(0) {
				return i
			}
		}
		return -1
	}
	want := pos()
	for _, tc := range []struct {
		name   string
		clicks []int
		phase  time.Duration
	}{
		{"slow", []int{1, 1, 1, 1, 1, -1, -1, -1, -1, -1}, 10 * time.Millisecond},
		{"to and fro", []int{1, -1, 1, -1, 1, 1, -1, -1}, 15 * time.Millisecond},
		{"fast", []int{1, 1, 1, 1, 1}, time.Millisecond},
		{"fast back", []int{-1, -1, -1, -1, -1}, time.Millisecond},
		{"back at once", []int{1, 1, 1, -1, -1}, 5 * time.Millisecond},
	} {
		for _, d := range tc.clicks {
			f.click(d, tc.phase)
			want -= d
		}
		time.Sleep(150 * time.Millisecond)
		if got := pos(); got != want {
			t.Errorf("%s: step %d of the ladder, want %d", tc.name, got, want)
			want = got
		}
	}
}
