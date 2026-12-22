// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"errors"
	"fmt"
	"math/bits"
	"sync"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// Panel matrix synthesis (ADR-PANEL-SERIAL-SCAN). The scan's 64 bits arrive
// as eight bytes, row 1 first; within a row, frame bit k is key position k+1.
// The panel decoder speaks the factory's words: 0x67 rows 1 (high byte) and 2,
// 0x66 rows 3 and 4, 0x65 rows 5 and 6, 0x64 rows 7 and 8, positions 1..8 at
// bits 6, 7, 5, 4, 3, 2, 1, 0 of each byte, active low. Positions 1 and 2 are
// the row's knob phases; the factory image turned them into a direction (bit
// 6 low clockwise, bit 7 low counter-clockwise) and a shared magnitude word.
// The fabric counts each knob's quadrature steps, and ReadMatrix rebuilds the
// factory words from the counts, one knob per read in the decoder's order.
var panelPositionBit = [8]uint{6, 7, 5, 4, 3, 2, 1, 0}

// panelSteppedRow marks the rows whose knobs step once per read (T/div,
// CH2 V/div, CH1 V/div); the others take their whole pending count.
var panelSteppedRow = [8]bool{false, false, true, true, true, false, false, false}

const (
	// panelCountsPerDetent is quadrature transitions per knob detent: five
	// T/div clicks count 20, resting at phase 11.
	panelCountsPerDetent = 4
	// panelKnobSign maps counting up to clockwise.
	panelKnobSign = 1
	// panelMagnitudeMax matches the panel decoder's runaway guard.
	panelMagnitudeMax = 200
)

// panelKnobs is the ReadMatrix state: the last counts read and the steps not
// yet reported, per row.
type panelKnobs struct {
	primed  bool
	last    [8]uint8
	pending [8]int
}

// panelScanState is the scan's settings and the knob state ReadMatrix
// advances; the image loads reset the fabric, so the settings are kept to
// apply again after each.
type panelScanState struct {
	mu        sync.Mutex
	cfg       sramcapture.PanelConfig
	set       bool
	knobs     panelKnobs
	rejects   int       // implausible scan reads dropped
	rejectLog time.Time // last logged reject
	// the knob tally (diagnostic): what the fabric counted and what the
	// reads reported since the last log line
	tally struct {
		at, last time.Time
		reads    int
		gap      time.Duration
		counts   [8]int
		steps    [8]int
	}
}

// SetPanelScan stores the front-panel scan settings and applies them; image
// loads reset the fabric, so ApplyPanelScan re-applies them after each load.
// TRLC-LINKS: REQ-SDS-022
func (b *Board) SetPanelScan(p sramcapture.PanelConfig) error {
	b.scan.mu.Lock()
	b.scan.cfg, b.scan.set = p, true
	b.scan.mu.Unlock()
	return b.ApplyPanelScan()
}

// ApplyPanelScan writes the scan settings when the loaded image has the
// block; images without it are left alone.
// TRLC-LINKS: REQ-SDS-022
func (b *Board) ApplyPanelScan() error {
	b.scan.mu.Lock()
	p, set := b.scan.cfg, b.scan.set
	b.scan.mu.Unlock()
	if !set {
		p = sramcapture.PanelDefault
	}
	if b.mem == nil {
		return nil
	}
	if ok, err := b.mem.SupportsPanel(); err != nil || !ok {
		return err
	}
	b.scan.mu.Lock()
	b.scan.knobs.primed = false
	b.scan.mu.Unlock()
	return b.mem.ConfigurePanel(p)
}

// PanelScan reads the last panel frame and its counters.
// TRLC-LINKS: REQ-SDS-022
func (b *Board) PanelScan() (sramcapture.PanelFrame, error) {
	if b.mem == nil {
		return sramcapture.PanelFrame{}, errors.New("engine: no SRAM fabric")
	}
	ok, err := b.mem.SupportsPanel()
	if err != nil {
		return sramcapture.PanelFrame{}, fmt.Errorf("engine: fabric lacks the panel scan: %w", err)
	}
	if !ok {
		return sramcapture.PanelFrame{}, errors.New("engine: fabric lacks the panel scan")
	}
	return b.mem.ReadPanel()
}

// MatrixSynthesized reports that ReadMatrix builds knob state from counts, so
// every read may decode knobs (no mid-detent phase to misread).
// TRLC-LINKS: REQ-SDS-022
func (b *Board) MatrixSynthesized() bool { return b.mem != nil }

// ReadMatrix is the panel's key-matrix request: the factory's five words
// [0x64, 0x65, 0x66, 0x67, 0x69], rebuilt from the panel scan. ok is false
// when the loaded image has no scan block. ANY: the read takes the
// fabric's lock.
// TRLC-LINKS: REQ-SDS-022
func (b *Board) ReadMatrix() ([5]uint16, bool) {
	if b.mem == nil {
		return [5]uint16{}, false
	}
	if ok, err := b.mem.SupportsPanel(); err != nil || !ok {
		return [5]uint16{}, false
	}
	f, err := b.mem.ReadPanel()
	if err != nil {
		return [5]uint16{}, false
	}
	b.scan.mu.Lock()
	defer b.scan.mu.Unlock()
	before := b.scan.knobs
	m, ok := panelMatrix(f, &b.scan.knobs)
	b.tallyKnobs(f, &before, m, ok)
	if !ok {
		// Rare and diagnostic: log the raw read, at most one a second.
		b.scan.rejects++
		if now := b.now(); now.Sub(b.scan.rejectLog) >= time.Second {
			b.scan.rejectLog = now
			b.logf("panel: implausible scan read dropped (%d so far): words %04x knobs %04x frames %d", b.scan.rejects, f.Words, f.Knobs, f.Frames)
		}
	}
	return m, ok
}

// Plausibility limits for one scan read. A hand holds at most a few keys and
// turns a knob a few detents between reads (40 ms or less apart). A read
// while the fabric loses power or restarts is garbage: zero words press all
// 48 keys, and counters reading 0 or 0xff jump every knob by up to 31 detents.
// Without these limits a power cycle can bring the scope up with the trigger
// level 39 steps up, both positions 12 down and the trigger source and slope
// pushed.
const (
	panelMaxKeysDown   = 3
	panelMaxCountsRead = 6 * panelCountsPerDetent
)

// panelMatrix converts one scan read into the factory words, advancing the
// knob state. ok is false for an implausible read: it yields no keys or
// steps, and the knob counts re-prime on the next read.
// TRLC-LINKS: REQ-SDS-022
func panelMatrix(f sramcapture.PanelFrame, k *panelKnobs) ([5]uint16, bool) {
	var m [5]uint16
	for i := range m[:4] {
		m[i] = 0xffff
	}
	down := 0
	for row := range 8 {
		b := uint8(f.Words[row/2] >> (8 * uint(row%2)) & 0xff)
		down += 6 - bits.OnesCount8(b&0xfc) // keys at positions 2..7 read low when down
		if k.primed {
			d := int(int8(uint8(f.Knobs[row/2]>>(8*uint(row%2))&0xff) - k.last[row])) //nolint:gosec // G115: the counter's 8-bit difference is a signed step
			if d > panelMaxCountsRead || d < -panelMaxCountsRead {
				down = panelMaxKeysDown + 1
			}
		}
	}
	if down > panelMaxKeysDown {
		k.primed = false
		return [5]uint16{0xffff, 0xffff, 0xffff, 0xffff, 0}, false
	}
	for row := range 8 {
		b := uint8(f.Words[row/2] >> (8 * uint(row%2)) & 0xff)
		word, shift := 3-row/2, uint(8)
		if row%2 == 1 {
			shift = 0
		}
		for pos := 2; pos < 8; pos++ {
			if b&(1<<uint(pos)) == 0 {
				m[word] &^= 1 << (panelPositionBit[pos] + shift)
			}
		}
		count := uint8(f.Knobs[row/2] >> (8 * uint(row%2)) & 0xff)
		if k.primed {
			k.pending[row] += panelKnobSign * int(int8(count-k.last[row])) //nolint:gosec // G115: the counter's 8-bit difference is a signed step
		}
		k.last[row] = count
	}
	k.primed = true
	for row := range 8 {
		steps := k.pending[row] / panelCountsPerDetent
		if steps == 0 {
			continue
		}
		if panelSteppedRow[row] {
			if steps > 0 {
				steps = 1
			} else {
				steps = -1
			}
		}
		k.pending[row] -= steps * panelCountsPerDetent
		mag := steps
		if mag < 0 {
			mag = -mag
		}
		if mag > panelMagnitudeMax {
			mag = panelMagnitudeMax
		}
		word, shift := 3-row/2, uint(8)
		if row%2 == 1 {
			shift = 0
		}
		bit := panelPositionBit[0] // clockwise
		if steps < 0 {
			bit = panelPositionBit[1]
		}
		m[word] &^= 1 << (bit + shift)
		m[4] = uint16(mag) //nolint:gosec // G115: mag is 0..panelMagnitudeMax
		break
	}
	return m, true
}

// tallyKnobs logs, at most once a second while a knob turns, what the
// fabric counted on each knob's row against the steps the reads reported:
// where a detent is lost shows as a difference, a late read as a long gap.
// TRLC-LINKS: REQ-SDS-022
func (b *Board) tallyKnobs(f sramcapture.PanelFrame, before *panelKnobs, m [5]uint16, ok bool) {
	t := &b.scan.tally
	now := b.now()
	if !t.last.IsZero() {
		t.gap = max(t.gap, now.Sub(t.last))
	}
	t.last = now
	t.reads++
	if before.primed {
		for row := range 8 {
			d := int(int8(uint8(f.Knobs[row/2]>>(8*uint(row%2))&0xff) - before.last[row])) //nolint:gosec // G115: the counter's signed step
			if d < 0 {
				d = -d
			}
			t.counts[row] += d
		}
	}
	if ok && m[4] != 0 {
		// the row reported: the one whose pending fell
		for row := range 8 {
			was := before.pending[row]
			if before.primed {
				was += panelKnobSign * int(int8(uint8(f.Knobs[row/2]>>(8*uint(row%2))&0xff)-before.last[row])) //nolint:gosec // G115: as above
			}
			if fell := was - b.scan.knobs.pending[row]; fell != 0 {
				if fell < 0 {
					fell = -fell
				}
				t.steps[row] += fell / panelCountsPerDetent
			}
		}
	}
	if t.at.IsZero() {
		t.at = now
	}
	if now.Sub(t.at) < time.Second {
		return
	}
	moved := false
	for row := range 8 {
		moved = moved || t.counts[row] != 0 || t.steps[row] != 0
	}
	if moved {
		b.logf("panel: knob tally: counts %v (4 a detent) steps reported %v pending %v; %d reads, longest gap %dms, rejects %d",
			t.counts, t.steps, b.scan.knobs.pending, t.reads, t.gap.Milliseconds(), b.scan.rejects)
	}
	t.at, t.reads, t.gap = now, 0, 0
	t.counts, t.steps = [8]int{}, [8]int{}
}
