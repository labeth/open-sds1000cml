// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"math"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// The fabric's edge comparator reads the converters' raw codes, taken by turns
// from cores whose offsets lie up to 11 codes apart, and the record is shown with
// them taken off. A level sent as it reads on the record is crossed by the
// outermost core first: a rising edge fired where the signal was 6.6 codes short
// of the level, a quarter of a division, at every V/div. The levels it triggered
// at then ran from that far above the signal's bottom to as far above its top,
// where one core's noise fired without an edge. So the level is sent as the core
// that decides will read it.

// comparedWords is what the edge comparator of the image a capture runs on reads.
type comparedWords uint8

const (
	rawFirst comparedWords = iota // each raw sample: the first core past the level fires
	rawHeld                       // the raw samples, five on end past the level: the last core decides
	averaged                      // the decimated words, an average over the cores
)

// averagedHysteresis is the least re-arm band on averaged words, whose noise is below half
// a code: a square of 7.5 codes, .3 divisions, passes it from its middle, rounded or not.
const averagedHysteresis = 3

// compares is what the comparator reads in a capture of plan pp: selected_trigger and
// trigger_sustain of fpga/common/top.v:228-243. Every image compares the raw samples at every
// timebase, and holds a crossing for a sample of every core where it decimates.
// The images with STREAM_CAPTURE (stream and bits, fpga/build.ts) give it, decimated,
// the words they stream: precision.v's average over the cores, whose offsets cancel.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func (pp *planPart) compares() comparedWords {
	switch {
	case pp.peaks && pp.decimLog2 != 0: // the stream image's plans
		return averaged
	case pp.decimLog2 != 0:
		return rawHeld
	}
	return rawFirst
}

// edgeLevel is an edge trigger's level for the comparator: its code on the record,
// and how far the channel's lowest and highest core read from the record there.
type edgeLevel struct {
	pair   bool // the trigger fires on the edge comparator's crossings: an edge, a pulse, a video line
	on     bool // the level is placed among the cores
	code   float64
	lo, hi float64
	least  uint8 // the least re-arm band, codes
}

// band is the re-arm band of a comparator that reads words, for a trigger on its
// crossings whose planned band is raw. The comparator holds the band
// against the words that it holds the level against (level_low, level_high of top.v),
// so it spans the cores only where one core alone fires: there the core at the other
// end arms it again.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func (e *edgeLevel) band(raw uint8, words comparedWords) uint8 {
	switch {
	case words == averaged && e.least == minHysteresis:
		return averagedHysteresis
	case words != rawFirst:
		return e.least
	case e.on:
		return uint8(min(max(math.Ceil(e.hi-e.lo)+2, float64(e.least)), 255))
	}
	return raw
}

// edgeLevel is the level of v volts at channel ch's tip; off when no core offsets
// are known, or beyond the converters' range, whose end the level is held at.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func (in *trigInputs) edgeLevel(ch int, v float64, least uint8) edgeLevel {
	ch &= 1
	code := in.scale[ch].Word(v)
	if !in.haveOffsets || !(code > 0 && code < 255) {
		return edgeLevel{pair: true, least: least}
	}
	e := edgeLevel{pair: true, on: true, code: code, lo: math.Inf(1), hi: math.Inf(-1), least: least}
	for k, off := range in.offsets[ch] {
		off += in.slopes[ch][k] * (code - 128)
		e.lo, e.hi = min(e.lo, off), max(e.hi, off)
	}
	return e
}

// place sets c's comparator level and re-arm band for a comparator that reads words. The
// first core past the level fires: the highest on a rising edge, the lowest on a
// falling one. Held, the last core decides, which is also the one that arms.
// An average is read as the record shows it: the level stands as it was set.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func (e *edgeLevel) place(c *sramcapture.Config, words comparedWords) {
	if e.pair {
		c.TriggerHysteresis = e.band(c.TriggerHysteresis, words)
	}
	if !e.on || words == averaged {
		return
	}
	held := words == rawHeld
	off := e.hi
	if c.Falling != held {
		off = e.lo
	}
	c.TriggerLevel = uint8(math.Round(min(max(e.code+off, 0), 255)))
}
