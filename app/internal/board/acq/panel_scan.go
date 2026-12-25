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
// factory words from the counts, one knob per read in the decoder's order,
// with every detent it turned since it was last reported.
var panelPositionBit = [8]uint{6, 7, 5, 4, 3, 2, 1, 0}

const (
	// panelCountsPerDetent is quadrature transitions per knob detent: five
	// T/div clicks count 20, resting at phase 11.
	panelCountsPerDetent = 4
	// panelKnobSign maps counting up to clockwise.
	panelKnobSign = 1
	// panelMagnitudeMax is the most detents one read reports; the rest wait
	// for the next.
	panelMagnitudeMax = 200
)

// panelDetentRow marks the knobs that click (T/div, CH2 V/div, CH1 V/div):
// they rest with both phases high, four counts a click. The others (the
// positions, the trigger level, Adjust) turn smoothly and rest anywhere;
// four counts are one step of theirs.
var panelDetentRow = [8]bool{false, false, true, true, true, false, false, false}

// panelKnobs is the ReadMatrix state: the last counts read, when, and the
// steps not yet reported, per row.
type panelKnobs struct {
	primed  bool
	at      time.Time
	last    [8]uint8
	pending [8]int
	turn    [8]int // the way a smooth knob last turned, ±1
	back    [8]int // counts it has since gone the other way
}

// panelScanState is the scan's settings and the knob state ReadMatrix
// advances; the image loads reset the fabric, so the settings are kept to
// apply again after each.
type panelScanState struct {
	mu        sync.Mutex
	cfg       sramcapture.PanelConfig
	set       bool
	knobs     panelKnobs
	quiet     time.Time // reads are not used until then (scanSettles)
	rejects   int       // implausible scan reads dropped
	rejectLog time.Time // last logged reject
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

// scanSettle is how long the panel's reads are not used after an image load:
// the scan's first frames read wrong, for 160 ms at most as seen (bits a few
// places off, 164 frames in), which is a key pressed that nobody touched.
const scanSettle = 300 * time.Millisecond

// scanSettles notes an image load just made.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-022
func (b *Board) scanSettles() {
	b.scan.mu.Lock()
	b.scan.quiet = b.now().Add(scanSettle)
	b.scan.mu.Unlock()
}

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
	if b.now().Before(b.scan.quiet) {
		return [5]uint16{}, false
	}
	m, ok := panelMatrix(f, &b.scan.knobs, b.now())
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
// turns a knob a few detents between reads 40 ms apart, and more between
// reads further apart (a busy processor reads late): panelMaxCounts. A read
// while the fabric loses power or restarts is garbage: zero words press all
// 48 keys, and counters reading 0 or 0xff jump every knob by up to 31 detents.
// Without these limits a power cycle can bring the scope up with the trigger
// level 39 steps up, both positions 12 down and the trigger source and slope
// pushed.
const (
	panelMaxKeysDown   = 3
	panelMaxCountsRead = 6 * panelCountsPerDetent
	// panelMaxCountsLate caps the limit of a late read: a counter reset to
	// 0 or 0xff from most counts still shows as a jump, and the 8-bit
	// difference keeps its sign.
	panelMaxCountsLate = 24 * panelCountsPerDetent
	// panelDetentsPerS is faster than a hand spins a knob.
	panelDetentsPerS = 100
)

// panelMaxCounts is the most a knob may have counted in gap, the time since
// the last read.
// TRLC-LINKS: REQ-SDS-022
func panelMaxCounts(gap time.Duration) int {
	if gap <= 40*time.Millisecond {
		return panelMaxCountsRead
	}
	late := int(min(gap-40*time.Millisecond, time.Second) * panelDetentsPerS / time.Second)
	return min(panelMaxCountsRead+late*panelCountsPerDetent, panelMaxCountsLate)
}

// panelReverse is how many counts back are a smooth knob turned the other
// way; one is its contact standing on an edge.
const panelReverse = 2

// count adds d counts of row's knob to its pending ones; high: both its
// phases read high. A clicking knob at rest stands on a whole click, so a
// count the scan missed there is made good and never shifts the clicks after
// it. A smooth knob turned back starts from where it turned: the rest of a
// step the other way would make the first step back take up to seven counts.
// TRLC-LINKS: REQ-SDS-022
func (k *panelKnobs) count(row, d int, high bool) {
	k.pending[row] += d
	if panelDetentRow[row] {
		if high {
			half := panelCountsPerDetent / 2
			if k.pending[row] < 0 {
				half = -half
			}
			k.pending[row] = (k.pending[row] + half) / panelCountsPerDetent * panelCountsPerDetent
		}
		return
	}
	switch way := max(min(d, 1), -1); {
	case d == 0:
	case way != -k.turn[row]:
		k.turn[row], k.back[row] = way, max(k.back[row]-way*d, 0)
	default:
		if k.back[row] += way * d; k.back[row] >= panelReverse {
			d = way * k.back[row]
			k.pending[row] = (k.pending[row]-d)/panelCountsPerDetent*panelCountsPerDetent + d
			k.turn[row], k.back[row] = way, 0
		}
	}
}

// panelMatrix converts the scan read at now into the factory words, advancing
// the knob state. ok is false for an implausible read: it yields no keys or
// steps, and the knob counts re-prime on the next read.
// TRLC-LINKS: REQ-SDS-022
func panelMatrix(f sramcapture.PanelFrame, k *panelKnobs, now time.Time) ([5]uint16, bool) {
	var m [5]uint16
	for i := range m[:4] {
		m[i] = 0xffff
	}
	down, most := 0, panelMaxCounts(now.Sub(k.at))
	k.at = now
	for row := range 8 {
		b := uint8(f.Words[row/2] >> (8 * uint(row%2)) & 0xff)
		down += 6 - bits.OnesCount8(b&0xfc) // keys at positions 2..7 read low when down
		if k.primed {
			d := int(int8(uint8(f.Knobs[row/2]>>(8*uint(row%2))&0xff) - k.last[row])) //nolint:gosec // G115: the counter's 8-bit difference is a signed step
			if d > most || d < -most {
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
			k.count(row, panelKnobSign*int(int8(count-k.last[row])), b&3 == 3) //nolint:gosec // G115: the counter's 8-bit difference is a signed step
		}
		k.last[row] = count
	}
	k.primed = true
	for row := range 8 {
		steps := k.pending[row] / panelCountsPerDetent
		if steps == 0 {
			continue
		}
		steps = max(min(steps, panelMagnitudeMax), -panelMagnitudeMax)
		k.pending[row] -= steps * panelCountsPerDetent
		mag := max(steps, -steps)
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
