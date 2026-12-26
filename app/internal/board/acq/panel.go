// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/bus"
)

// The MAX V's CS3 registers the panel port writes: the lamp latch, the
// vertical offset DACs and the trigger comparator DAC quad.
const (
	cs3LEDLo     = 0x09
	cs3LEDHi     = 0x0a
	cs3LEDStrobe = 0x0b
	cs3OffC1Lo   = 0x10
	cs3OffC1Hi   = 0x30
	cs3OffC2Lo   = 0x11
	cs3OffC2Hi   = 0x31
	cs3LevelALo  = 0x14
	cs3LevelAHi  = 0x34
	cs3LevelBLo  = 0x15
	cs3LevelBHi  = 0x35
)

// panelPort stages the CS3 words other goroutines set (the lamp word, the
// offset DACs, the trigger level DAC) and writes them on the owner: at a
// commit point (Service) all of them, between the bursts of a long read the
// lamps only, so a key press lights its lamp at once while a deep record is
// read and nothing else moves mid-read.
type panelPort struct {
	bus bus.Bus

	mu       sync.Mutex
	ledWord  uint16
	ledDirty bool
	ledInit  bool
	ledAt    time.Time // when the pending lamp word was staged
	offCode  [2]uint16
	offDirty [2]bool
	lvlCode  uint16
	lvlDirty bool

	// scaleGen counts what moves a channel's scale: an offset staged and
	// written, a relay or gain write (Board.writeFrontEnd). A roll drops
	// the data captured across one.
	scaleGen atomic.Uint64

	// moved is the settling time of the offset and level DACs flushed since
	// flushPanel last looked; 0: none was.
	moved time.Duration

	// lampLag hears how long a lamp word waited for its flush.
	lampLag func(time.Duration)
	// writeErr hears a failed write.
	writeErr func(error)
}

// stageLamps stages the lamp latch word: compare-on-change, the first word
// always.
// TRLC-LINKS: REQ-SDS-001
func (p *panelPort) stageLamps(word uint16) {
	p.mu.Lock()
	if !p.ledInit || word != p.ledWord {
		if !p.ledDirty {
			p.ledAt = time.Now()
		}
		p.ledWord, p.ledDirty, p.ledInit = word, true, true
	}
	p.mu.Unlock()
}

// stageOffset stages channel ch's offset DAC code: last write wins, no
// compare (the producer suppresses redundant writes).
// TRLC-LINKS: REQ-SDS-001
func (p *panelPort) stageOffset(ch int, code uint16) {
	p.mu.Lock()
	p.offCode[ch&1], p.offDirty[ch&1] = code, true
	p.mu.Unlock()
	p.scaleGen.Add(1)
}

// stageLevel stages the trigger comparator DAC code.
// TRLC-LINKS: REQ-SDS-001
func (p *panelPort) stageLevel(code uint16) {
	p.mu.Lock()
	p.lvlCode, p.lvlDirty = code, true
	p.mu.Unlock()
}

// TRLC-LINKS: REQ-SDS-001
func (p *panelPort) w3(sel, val uint16) bool {
	err := p.bus.Write(bus.PlaneCS3, sel, val)
	if err != nil && p.writeErr != nil {
		p.writeErr(err)
	}
	return err == nil
}

// pair writes a DAC's low byte, then its high byte, which latches both; the
// high byte is not written after a low one that failed.
// TRLC-LINKS: REQ-SDS-001
func (p *panelPort) pair(lo, hi, code uint16) bool {
	return p.w3(lo, code&0xff) && p.w3(hi, code>>8)
}

// again stages anew what a flush could not write, unless something newer was
// staged meanwhile: the code kept is then that one.
// TRLC-LINKS: REQ-SDS-001
func (p *panelPort) again(dirty *bool) {
	p.mu.Lock()
	*dirty = true
	p.mu.Unlock()
}

// flushLamps writes a staged lamp word: the latch strobe is one indivisible
// four-write burst, never interleaved with another CS3 write.
// TRLC-LINKS: REQ-SDS-001
func (p *panelPort) flushLamps() {
	p.mu.Lock()
	dirty, word, at := p.ledDirty, p.ledWord, p.ledAt
	p.ledDirty = false
	p.mu.Unlock()
	if !dirty {
		return
	}
	if p.lampLag != nil {
		p.lampLag(time.Since(at))
	}
	ok := p.w3(cs3LEDStrobe, 0)
	ok = p.w3(cs3LEDHi, word>>8) && ok
	ok = p.w3(cs3LEDLo, word&0xff) && ok
	if ok = p.w3(cs3LEDStrobe, 1) && ok; !ok {
		p.again(&p.ledDirty)
	}
}

// flush writes everything staged, in order: the lamps, the offset DACs (low
// byte, then the self-latching high byte), then the trigger level quad (both
// lanes the same code, high bytes self-latch). It reports whether a level
// was written, and which. What fails is written again at the next flush.
// TRLC-LINKS: REQ-SDS-001
func (p *panelPort) flush() (level bool, code uint16) {
	p.mu.Lock()
	level, code = p.lvlDirty, p.lvlCode
	off, offDirty := p.offCode, p.offDirty
	p.lvlDirty = false
	p.offDirty = [2]bool{}
	p.mu.Unlock()
	p.flushLamps()
	if level {
		p.moved = max(p.moved, levelSettle)
	}
	if offDirty[0] || offDirty[1] {
		p.moved = max(p.moved, frontEndSettle)
		p.scaleGen.Add(1)
	}
	if offDirty[0] && !p.pair(cs3OffC1Lo, cs3OffC1Hi, off[0]) {
		p.again(&p.offDirty[0])
	}
	if offDirty[1] && !p.pair(cs3OffC2Lo, cs3OffC2Hi, off[1]) {
		p.again(&p.offDirty[1])
	}
	if level {
		a := p.pair(cs3LevelALo, cs3LevelAHi, code)
		if b := p.pair(cs3LevelBLo, cs3LevelBHi, code); !a || !b {
			p.again(&p.lvlDirty)
		}
	}
	return level, code
}
