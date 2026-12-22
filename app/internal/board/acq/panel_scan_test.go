package acq

import (
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// panelT0 is the time of the reads whose time does not matter.
var panelT0 = time.Unix(100, 0)

// Frames captured on the instrument (ADR-PANEL-SERIAL-SCAN).
var panelIdle = [4]uint16{0xfdfc, 0xffff, 0xfcff, 0xffff}

// TRLC-LINKS: REQ-SDS-022
func withBitLow(w [4]uint16, bit int) [4]uint16 {
	w[bit/16] &^= 1 << uint(bit%16)
	return w
}

// TRLC-LINKS: REQ-SDS-022
func TestPanelMatrixButtons(t *testing.T) {
	var k panelKnobs
	if m, _ := panelMatrix(sramcapture.PanelFrame{Words: panelIdle}, &k, panelT0); m != [5]uint16{0xffff, 0xffff, 0xffff, 0xffff, 0} {
		t.Fatalf("idle frame gave %04x", m)
	}
	for _, c := range []struct {
		name      string
		frameBit  int
		word, bit int
	}{
		{"RUN/STOP", 45, 1, 2}, // 0x65:2
		{"AUTO", 5, 3, 10},     // 0x67:10
		{"SINGLE", 37, 1, 10},  // 0x65:10
	} {
		m, _ := panelMatrix(sramcapture.PanelFrame{Words: withBitLow(panelIdle, c.frameBit)}, &k, panelT0)
		want := [5]uint16{0xffff, 0xffff, 0xffff, 0xffff, 0}
		want[c.word] &^= 1 << uint(c.bit)
		if m != want {
			t.Errorf("%s: got %04x want %04x", c.name, m, want)
		}
	}
}

// TRLC-LINKS: REQ-SDS-022
func TestPanelMatrixKnobs(t *testing.T) {
	var k panelKnobs
	frame := sramcapture.PanelFrame{Words: panelIdle}
	panelMatrix(frame, &k, panelT0)
	// Row 7 (trigger level, 0x64 high byte) three counts up; row 3 (T/div,
	// stepped) two counts down.
	// Four quadrature counts per detent.
	frame.Knobs[3] = 3 * panelCountsPerDetent
	frame.Knobs[1] = uint16(uint8(256 - 2*panelCountsPerDetent))
	// The decoder's priority serves T/div (row 3) first, then the trigger
	// level, each with its whole count.
	m, _ := panelMatrix(frame, &k, panelT0)
	if m[2] != 0xffff&^(1<<(8+7)) || m[0] != 0xffff || m[4] != 2 {
		t.Fatalf("T/div read %04x, want two counter-clockwise detents", m)
	}
	m, _ = panelMatrix(frame, &k, panelT0)
	if m[2] != 0xffff || m[0] != 0xffff&^(1<<(8+6)) || m[4] != 3 {
		t.Fatalf("trigger level read %04x: want clockwise, magnitude 3", m)
	}
	if m, _ = panelMatrix(frame, &k, panelT0); m[4] != 0 {
		t.Fatalf("steps left over: %04x", m)
	}
}

// Reads no hand can make - every key down, or a knob jumping more than six
// detents between reads - yield nothing and re-prime the knob counts.
// TRLC-LINKS: REQ-SDS-022
func TestPanelMatrixRejectsGarbage(t *testing.T) {
	var k panelKnobs
	idle := sramcapture.PanelFrame{Words: panelIdle}
	panelMatrix(idle, &k, panelT0)
	if _, ok := panelMatrix(sramcapture.PanelFrame{}, &k, panelT0); ok {
		t.Fatal("all-zero read (48 keys down) accepted")
	}
	// After the garbage the counts re-prime: a counter now far away is the
	// new baseline, not a 100-count turn.
	far := idle
	far.Knobs[3] = 100
	if m, ok := panelMatrix(far, &k, panelT0); !ok || m[4] != 0 {
		t.Fatalf("re-prime read: ok %v m %04x", ok, m)
	}
	jump := far
	jump.Knobs[3] = 100 + 40 // 10 detents in one read
	if _, ok := panelMatrix(jump, &k, panelT0); ok {
		t.Fatal("10-detent jump accepted")
	}
	two := sramcapture.PanelFrame{Words: withBitLow(withBitLow(panelIdle, 45), 5)}
	if _, ok := panelMatrix(two, &k, panelT0); !ok {
		t.Fatal("two keys down refused")
	}
}

// knobBench is a knob on the fabric's counter: counts turns it, read takes
// the scan after gap and adds the detents reported to sum.
type knobBench struct {
	k     panelKnobs
	frame sramcapture.PanelFrame
	now   time.Time
	pos   uint8
	row   int
	sum   int
}

// TRLC-LINKS: REQ-SDS-022
func newKnobBench(row int, pos uint8) *knobBench {
	b := &knobBench{now: panelT0, row: row, pos: pos, frame: sramcapture.PanelFrame{Words: [4]uint16{0xffff, 0xffff, 0xffff, 0xffff}}}
	b.turn(0)
	b.read(0)
	return b
}

// turn moves the knob n counts: the counter and its phases.
// TRLC-LINKS: REQ-SDS-022
func (b *knobBench) turn(n int) {
	b.pos += uint8(n)
	shift := 8 * uint(b.row%2)
	b.frame.Knobs[b.row/2] = b.frame.Knobs[b.row/2]&^(0xff<<shift) | uint16(b.pos)<<shift
	phase := [4]uint16{3, 2, 0, 1}[b.pos%4] // 0 counts from a click: both high
	b.frame.Words[b.row/2] = b.frame.Words[b.row/2]&^(3<<shift) | phase<<shift
}

// TRLC-LINKS: REQ-SDS-022
func (b *knobBench) read(gap time.Duration) bool {
	b.now = b.now.Add(gap)
	m, ok := panelMatrix(b.frame, &b.k, b.now)
	if m[4] == 0 {
		return ok
	}
	sel, bit := m[3-b.row/2], uint(8)
	if b.row%2 == 1 {
		bit = 0
	}
	if sel&(1<<(panelPositionBit[0]+bit)) == 0 {
		b.sum += int(m[4])
	} else {
		b.sum -= int(m[4])
	}
	return ok
}

// N quick detents are N steps on every knob, both ways, however late and
// uneven the reads come, across the counter's wrap: none is lost, none
// reported twice, and the last read has them all.
// TRLC-LINKS: REQ-SDS-022
func TestPanelEveryDetentCountsOnce(t *testing.T) {
	gapsMs := []int{6, 40, 130, 14, 250, 40, 90}
	for row := range 8 {
		for _, dir := range []int{1, -1} {
			b := newKnobBench(row, 248)
			const detents = 60 // 40 a second, faster than a hand clicks
			turned := 0
			for i := 0; turned < detents*panelCountsPerDetent; i++ {
				gap := time.Duration(gapsMs[i%len(gapsMs)]) * time.Millisecond
				n := min(int(gap*160/time.Second), detents*panelCountsPerDetent-turned)
				turned += n
				b.turn(dir * n)
				if !b.read(gap) {
					t.Fatalf("row %d: a turn of %d counts in %v refused", row, n, gap)
				}
			}
			if b.sum != dir*detents {
				t.Errorf("row %d: %d detents gave %d steps", row, dir*detents, b.sum)
			}
		}
	}
}

// A smooth knob turned back moves within one step's counts, wherever in a
// step it turned; a contact standing on an edge moves nothing.
// TRLC-LINKS: REQ-SDS-022
func TestPanelSmoothKnobTurnsBackAtOnce(t *testing.T) {
	for extra := range panelCountsPerDetent {
		b := newKnobBench(7, 0)
		for range 2*panelCountsPerDetent + extra {
			b.turn(1)
			b.read(10 * time.Millisecond)
		}
		if b.sum != 2 {
			t.Fatalf("%d extra: %d steps on, want 2", extra, b.sum)
		}
		for range 20 {
			b.turn(-1)
			b.read(10 * time.Millisecond)
			b.turn(1)
			b.read(10 * time.Millisecond)
		}
		if b.sum != 2 {
			t.Fatalf("%d extra: a contact on an edge gave %d steps", extra, b.sum-2)
		}
		for range panelCountsPerDetent {
			b.turn(-1)
			b.read(10 * time.Millisecond)
		}
		if b.sum != 1 {
			t.Errorf("%d extra: one step back left %d, want 1", extra, b.sum)
		}
	}
}

// A count the scan missed on a clicking knob costs no click, then or later.
// TRLC-LINKS: REQ-SDS-022
func TestPanelClickingKnobKeepsItsClicks(t *testing.T) {
	b := newKnobBench(2, 0)
	for i := range 10 {
		b.turn(4)
		if i == 3 { // a skipped phase: the fabric drops both its counts
			b.frame.Knobs[1] -= 2
			b.pos -= 2
		}
		// both phases high at rest, whatever the count
		b.frame.Words[1] |= 3
		b.read(40 * time.Millisecond)
		if b.sum != i+1 {
			t.Fatalf("click %d: %d steps", i+1, b.sum)
		}
	}
	for i := range 10 {
		b.turn(-4)
		b.frame.Words[1] |= 3
		b.read(40 * time.Millisecond)
		if b.sum != 9-i {
			t.Fatalf("click back %d: %d steps left", i+1, b.sum)
		}
	}
}

// TRLC-LINKS: REQ-SDS-022
func BenchmarkPanelMatrix(b *testing.B) {
	var k panelKnobs
	f := sramcapture.PanelFrame{Words: [4]uint16{0xffff, 0xfffb, 0xffff, 0xffff}, Knobs: [4]uint16{0x0102, 0x0304, 0x0506, 0x0708}}
	for b.Loop() {
		f.Knobs[0]++
		panelMatrix(f, &k, panelT0)
	}
}
