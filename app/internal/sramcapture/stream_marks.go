// ENGMODEL-OWNER-UNIT: FU-APP-SRAMCAPTURE

package sramcapture

import (
	"context"
	"errors"
	"fmt"
)

// Stream edge marks (ADR-SOUND): the stream image's edge comparator, on the
// decimated words the stream carries, marks the stream word a level
// crossing falls in while a continuous stream runs. Register 19's bits 3
// and 4 ask for rising and falling marks; the channel and level are the
// trigger's (registers 6 and 7), latched live while the drum streams.
// Reads: 54 the capability (0x4D01; 0x4D02: in a stream of bucket extremes the
// comparator reads the extremes, and no averages), 55 the rising marks' count (wrapping),
// 56/57 the newest rising mark's word ordinal, 58 the falling count, 59/60
// the newest falling mark's word. A count read equal before and after its
// word belongs to it.

// streamMarkCapability is register 54 of an image with stream marks.
const streamMarkCapability = 0x4D01

// streamMarkExtremes is register 54 of an image whose marks in a stream of
// extremes are the extremes' own.
const streamMarkExtremes = 0x4D02

// StreamMarkMode chooses the directions marked.
type StreamMarkMode struct {
	Rise, Fall bool
	// Peak: the stream is of bucket extremes, {max2, max1, min2, min1}, in place of
	// averages; the marks are the same.
	Peak bool
}

// bits is the mode's register 19 bits.
// TRLC-LINKS: REQ-SDS-272
func (m StreamMarkMode) bits() uint16 {
	v := uint16(0)
	if m.Peak {
		v |= 4
	}
	if m.Rise {
		v |= 8
	}
	if m.Fall {
		v |= 16
	}
	return v
}

// StreamMarkRead is the image's newest marks.
type StreamMarkRead struct {
	RiseCount, FallCount uint16
	RiseWord, FallWord   uint32
}

// StreamMarksSupported reports an image with stream marks.
// TRLC-LINKS: REQ-SDS-272
func (c *Capture) StreamMarksSupported() bool {
	v := c.streamMarks()
	return v == streamMarkCapability || v == streamMarkExtremes
}

// StreamMarksAverages reports an image whose marks are of averaged words even in
// a stream of bucket extremes: a pulse shorter than a bucket is in the extremes and makes no mark.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-272
func (c *Capture) StreamMarksAverages() bool { return c.streamMarks() == streamMarkCapability }

// streamMarks is the marks' capability register, 0 for an image without one.
// TRLC-LINKS: REQ-SDS-272
func (c *Capture) streamMarks() uint16 {
	c.mu.Lock()
	defer c.mu.Unlock()
	rev, err := c.read(13)
	if err != nil || rev != 11 {
		return 0
	}
	v, err := c.read(54)
	if err != nil {
		return 0
	}
	return v
}

// StartStreamMarked starts a continuous stream of decimated words (cfg's
// decimation, no trigger) with the marks asked for.
// TRLC-LINKS: REQ-SDS-272, REQ-SDS-265, REQ-SDS-035
func (c *Capture) StartStreamMarked(ctx context.Context, cfg Config, m StreamMarkMode) error {
	if cfg.DecimationLog2 < 8 || cfg.DecimationLog2 > 20 {
		return fmt.Errorf("sramcapture: stream decimation %d, need 8..20", cfg.DecimationLog2)
	}
	c.mu.Lock()
	rev, err := c.read(13)
	if err == nil && rev != 11 {
		err = errors.New("sramcapture: stream requires revision 11")
	}
	if err == nil {
		err = c.prepareStreamBuffers()
	}
	if err == nil {
		err = c.setStreamPace(StreamPace{}) // the decimation's words, whatever an earlier stream paced
	}
	if err == nil {
		err = c.write(19, 1|2|m.bits()) // stream, continuous, the marks
		c.ringStream = false
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if err = c.Arm(ctx, cfg); err != nil {
		c.mu.Lock()
		_ = c.write(19, 0) // best effort: the arm's error is the one reported
		c.mu.Unlock()
	}
	return err
}

// SetStreamMarks changes the marks' channel, level, hysteresis and
// directions on the running stream, which marks nothing meanwhile.
// TRLC-LINKS: REQ-SDS-272
func (c *Capture) SetStreamMarks(ch int, level, hyst uint8, m StreamMarkMode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	word := uint16(1 | 16) // the ADC source, normal
	if ch&1 == 1 {
		word |= 64
	}
	if err := c.write(19, 1|2); err != nil {
		return err
	}
	if err := c.write(6, word); err != nil {
		return err
	}
	if err := c.write(7, uint16(level)|uint16(hyst)<<8); err != nil {
		return err
	}
	return c.write(19, 1|2|m.bits())
}

// ErrMarksChanging is marks that come faster than they can be read.
var ErrMarksChanging = errors.New("sramcapture: stream marks kept changing")

// StreamMarks reads the newest marks: each count is read before and after
// its word, and the pair read again (up to three times) when a mark came in
// between.
// TRLC-LINKS: REQ-SDS-272
func (c *Capture) StreamMarks() (StreamMarkRead, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var r StreamMarkRead
	for k, regs := range [2][3]uint16{{55, 56, 57}, {58, 59, 60}} {
		var count uint16
		var word uint32
		ok := false
		for try := 0; try < 3 && !ok; try++ {
			// count, word, count again in one batch (in this order)
			var v [4]uint16
			if err := c.readMany([]uint16{regs[0], regs[1], regs[2], regs[0]}, v[:]); err != nil {
				return r, err
			}
			count, word, ok = v[3], uint32(v[1])|uint32(v[2])<<16, v[0] == v[3]
		}
		if !ok {
			return r, ErrMarksChanging
		}
		if k == 0 {
			r.RiseCount, r.RiseWord = count, word
		} else {
			r.FallCount, r.FallWord = count, word
		}
	}
	return r, nil
}
