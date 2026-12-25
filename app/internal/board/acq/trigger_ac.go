// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"math"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
)

// AC coupling on this scope is a software transform: the front end
// passes DC, and an AC-coupled channel is shown with its mean at the
// centre, its offset not applied. A level set on that trace is a level
// above the channel's mean, and the fabric compares the raw codes; so an
// AC-coupled channel's codes are read relative to its mean (acZero): the
// trigger's level becomes that many codes above the mean, and the frames
// state the same scale, so the owner's placement on the frame finds the
// crossing where the fabric fired. The mean follows the records read,
// smoothed, and moves the trigger by whole codes only (acZero), each arm
// planning it again when it moved.

// acMean is the channels' smoothed means of the records read, in volts at
// the probe tip: a V/div or an offset set since moves the signal's codes, and
// the mean is read as the code it then has. With it, the whole code an
// AC-coupled channel's scale is zeroed at, at the scale at. OWNER.
type acMean struct {
	known [2]bool
	volts [2]float64
	zero  [2]float64
	at    [2]sample.Scale
}

// acMeanSamples bounds the samples a record's mean reads (strided).
const acMeanSamples = 65536

// noteMeans folds the channel means of frame f, a window of the halted
// record, into the smoothed means, both channels whatever their coupling, so
// a switch to AC starts from a known mean; the zero an AC channel's scale
// uses moves once the mean is a whole code away. A one-channel record tells
// nothing of the channel it does not show. OWNER.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-096
func (b *Board) noteMeans(f *sample.Frame) {
	a := &b.acMean
	at := b.recordFrontEnd()
	for i := range f.Traces {
		t := &f.Traces[i]
		ch := t.Ch & 1
		n := min(f.Len(), len(t.Codes8))
		if n <= 0 || b.rec.Quad && ch != b.armedQuadCh() {
			continue
		}
		step := max(1, n/acMeanSamples)
		sum, cnt := 0, 0
		for k := 0; k < n; k += step {
			sum += int(t.Codes8[k])
			cnt++
		}
		dc := at.dc[ch]
		mean := dc.Volts(float64(sum) / float64(cnt))
		if old := a.volts[ch]; a.known[ch] {
			if sum == 0 && old < mean || sum == 255*cnt && old > mean {
				mean = old // all off the screen: the rail is only a bound of it
			}
			mean = old + .25*(mean-old)
		}
		if code := acCode(dc, mean); !a.known[ch] || a.at[ch] != dc || math.Abs(code-a.zero[ch]) >= 1 {
			a.zero[ch], a.at[ch] = math.Round(code), dc
		}
		a.volts[ch], a.known[ch] = mean, true
	}
}

// acCode is mean volts v as a record code at scale dc, within the codes.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-096
func acCode(dc sample.Scale, v float64) float64 { return min(max(dc.Word(v), 0), 255) }

// acScale is the scale of channel ch, whose DC scale is dc, when it is
// AC-coupled and its mean known: codes relative to the mean, no offset.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-096
func (b *Board) acScale(ch int, fe hal.Channel, dc sample.Scale) (sample.Scale, bool) {
	a := &b.acMean
	if ch &= 1; fe.Coupling != hal.AC || !a.known[ch] {
		return sample.Scale{}, false
	}
	zero := a.zero[ch]
	if a.at[ch] != dc { // set since the mean was read
		zero = math.Round(acCode(dc, a.volts[ch]))
	}
	return sample.Scale{Zero: zero, PerCode: dc.PerCode}, true
}

// followACLevel plans the programmed trigger again when an AC-coupled
// channel's zero moved since it was planned (its level is codes above the
// channel's mean). OWNER, before an arm.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-096
func (b *Board) followACLevel() {
	k := &b.trig.kept
	if !k.ok || b.frontEnd == nil {
		return
	}
	if b.frontEnd.pending(0).Coupling != hal.AC && b.frontEnd.pending(1).Coupling != hal.AC {
		return
	}
	if in := b.trigInputs(); in == k.in {
		return
	}
	spec := k.spec
	if err := (*triggerFacet)(b).Program(spec); err != nil && b.log != nil {
		b.log("trigger: the AC level at the channel's mean: %v", err)
	}
}
