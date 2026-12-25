// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"fmt"
	"math"
	"math/bits"
	"slices"

	"github.com/labeth/open-dso-core/dsp"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

type plannerFacet Board

// Plan is the SRAM record for r: the full record at 2 ns a sample while
// ten divisions fit, else the smallest decimation that fits them (PlanSRAM),
// both channels always; a roll request is the roll the roll-stream
// preference chooses (chunks, or the stream image's peak pairs), the peak
// pairs whatever the preference when peak detect asks for them (r.Peaks). A decimated record is filtered to Q8.8 precision
// words (or box averages, or picked samples, on images that do so). The
// record is always the whole memory, so any depth up to it is served; a
// deeper one, or a feature of r.Need the record's content or depth cannot
// serve, is refused. A request of ScreenSamples gets a record of a screen
// and a half decimated to about that many a screen (LiveSRAMPlan).
// TRLC-LINKS: REQ-SDS-010
func (pl *plannerFacet) Plan(r hal.Request) (hal.Plan, error) {
	b := (*Board)(pl)
	switch {
	case r.Segments > 1:
		return hal.Plan{}, hal.Refuse("segmented memory", "the SRAM holds one record")
	case r.Mode == hal.Stream && slices.ContainsFunc(r.Need, func(f hal.Feature) bool { return f.Name == FeatureSound }):
		return soundPlan(r), nil
	case r.Mode == hal.RollMode && b.mem != nil && (r.Peaks || b.rollStream.Load()) && b.HasImage(ImageStream):
		return peakRollPlanOf(r), nil
	case r.Mode == hal.RollMode && b.mem != nil:
		return rollPlanOf(r), nil
	case r.Mode == hal.RollMode || r.Mode == hal.Stream:
		return hal.Plan{}, hal.Refuse("roll and stream plans", "they run on the stream image through the Streamer")
	case r.Mode == hal.Average || r.Mode == hal.HighRes && r.PrecisionHz <= 0:
		return hal.Plan{}, hal.Refuse(hal.ModeRefusal, "the FPGA records samples as they come: averaging and the enhanced resolution's filter are math on the records")
	case r.Depth < 0:
		return hal.Plan{}, hal.Refuse("record depth", "a depth is a count of samples")
	}
	for _, c := range r.Channels {
		if c < 0 || c > 1 {
			return hal.Plan{}, hal.Refuse("channel", "the record holds C1 and C2")
		}
	}
	trig := r.Trigger
	r.Trigger = nil
	p := PlanSRAM(r.TimePerDivS)
	if r.Mode == hal.HighRes {
		p = precisionPlan(r.TimePerDivS, r.PrecisionHz)
	}
	if live, ok := LiveSRAMPlan(p, r.ScreenSamples); r.ScreenSamples > 0 && ok {
		// a reader of about ScreenSamples a screen: a record of a screen
		// and a half, decimated to them, is captured and read in a fraction
		// of the whole memory's time (a bus search's look at 20ms/div)
		p = live
		p.Samples = min(p.Samples, max(3*p.Screen/2, 8192, r.Depth))
	}
	plan := hal.Plan{
		Request: r, Mode: r.Mode, SampleS: p.SampleS, Depth: p.Samples, AcqDecim: 1 << p.Log,
		Segments: 1, WinSamples: p.Screen,
		Content: sample.ContentSetOf(sample.RawFullRate, sample.PeakPairs),
	}
	if p.Log != 0 {
		if r.Mode == hal.PeakDetect {
			if why := b.peakDetectWhy(trig); why != "" {
				return hal.Plan{}, hal.Refuse(hal.ModeRefusal, why)
			}
			if plan = peakPlan(r); r.Depth > plan.Depth || slices.ContainsFunc(r.Need, func(f hal.Feature) bool { return f.Accepts&plan.Content == 0 || f.MinDepth > plan.Depth }) {
				return hal.Plan{}, hal.Refuse(hal.ModeRefusal, "a tool that runs needs samples, not extremes")
			}
			return plan, nil
		}
		plan.Content = sample.ContentSetOf(sample.RawDecimated, sample.PeakPairs)
		caps := b.trig.caps
		plan.Pick = caps.PickDecim
		if !caps.BoxDecim {
			plan.Precision = hal.PrecisionSpec{RateHz: 1 / p.SampleS, PassbandHz: dsp.CIC3Passband / p.SampleS}
		}
	}
	if p.Log == 0 && b.quadFor(r, trig) {
		// both converter paths on the one channel: twice the rate and the samples
		plan.SampleS, plan.Depth, plan.WinSamples = p.SampleS/2, 2*p.Samples, 2*p.Screen
		plan.IndexStep = quadIndexStep
		plan.Note = "one channel on: both converters sample it, 1 GS/s"
	}
	if r.Mode == hal.PeakDetect && p.Log == 0 {
		plan.Note = "peak detect at the full rate reads the samples themselves"
	}
	if r.Depth > plan.Depth {
		return hal.Plan{}, hal.Refuse("record depth", fmt.Sprintf("%d samples: the SRAM record at this time/div holds %d", r.Depth, plan.Depth))
	}
	for _, f := range r.Need {
		if f.Accepts&plan.Content == 0 {
			return hal.Plan{}, hal.Refuse(f.Name, fmt.Sprintf("the record at this time/div holds %v, none of which it takes", plan.Content))
		}
		if f.MinDepth > plan.Depth {
			return hal.Plan{}, hal.Refuse(f.Name, fmt.Sprintf("needs %d samples, the SRAM record holds %d", f.MinDepth, plan.Depth))
		}
	}
	return plan, nil
}

// noPeakDetect is why a decimated record has no peak detect.
const noPeakDetect = "not available at 500 us/div and slower yet, except while it rolls"

// soundPlan is the audio stream: both channels' averages over 2^soundLog2
// samples, gap-free on the stream image (Streamer), whatever the timebase.
// TRLC-LINKS: REQ-SDS-265
func soundPlan(r hal.Request) hal.Plan {
	r.Channels = []int{0, 1}
	return hal.Plan{
		Request: r, Mode: hal.Stream, SampleS: float64(uint64(1)<<soundLog2) / 500e6, Depth: int(sramcapture.Words), AcqDecim: 1 << soundLog2,
		Segments: 1, Content: sample.ContentSetOf(sample.RawDecimated), Note: "the audio stream: averages of 2^13 samples",
	}
}

// planConfig is plan p as the capture configuration's plan fields: the
// decimation, picking, the record's words and those before the trigger.
// TRLC-LINKS: REQ-SDS-010
func planConfig(p hal.Plan) (planPart, error) {
	var pp planPart
	if p.AcqDecim < 1 || bits.OnesCount(uint(p.AcqDecim)) != 1 {
		return pp, hal.Refuse("decimation", "the fabric decimates by powers of two")
	}
	log := bits.TrailingZeros(uint(p.AcqDecim))
	peaks := p.Mode == hal.PeakDetect && log != 0
	if peaks {
		log++ // two samples a bucket
	}
	if log != 0 && (log < 4 || log > 20) {
		return pp, hal.Refuse("decimation", "the fabric decimates by 16 to 2^20")
	}
	if p.Request.PretrigRoom < 0 {
		return pp, hal.Refuse("pretrigger room", "the room before the trigger is a count of samples")
	}
	pp.source, pp.decimLog2, pp.pick = sramcapture.ADC, uint8(log), p.Pick && log != 0 //nolint:gosec // G115: 0 or 4..20
	// A raw word packs two samples, a decimated one one: the divisions by
	// the samples a word are shifts (the Cortex-A8 has no divide
	// instruction, and the owner configures at every pass and look).
	pp.quad = quadPlan(p)
	if pp.quad {
		pp.quadCh = uint8(p.Request.Channels[0]) //nolint:gosec // G115: quadPlan takes channel 0 or 1
	}
	pp.peaks = peaks
	shift := BoolInt(log == 0 || peaks) + BoolInt(pp.quad)
	pp.perWord, pp.shift = 1<<shift, uint8(shift)          //nolint:gosec // G115: 0..2
	pp.words = uint32((p.Depth + pp.perWord - 1) >> shift) //nolint:gosec // G115: the plan's samples fit the SRAM
	if pp.words == 0 || pp.words > sramcapture.Words {
		return planPart{}, hal.Refuse("record depth", "the SRAM holds one record of its whole memory")
	}
	frac := p.Request.PretrigFrac
	if !(frac >= 0 && frac <= 1) {
		frac = .5
	}
	pre := uint32(math.Floor(float64(pp.words)*frac)) + uint32(p.Request.PretrigRoom>>shift) //nolint:gosec // G115: a room of samples within the record
	pp.pre = min(pre, pp.words-1)
	pp.sampleS = p.SampleS
	return pp, nil
}
