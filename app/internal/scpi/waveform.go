// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"fmt"

	"github.com/labeth/open-dso-core/sample"
	core "github.com/labeth/open-dso-core/scpi"
	"github.com/labeth/open-dso-core/scpi/wave"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
)

// waveform implements Cn:WF? DAT2|DESC (spec 11 §4): the byte-exact LeCroy
// block. Reply shape: "Cn:WF ALL,#9<9-digit count><payload>\n", whatever
// CHDR says.
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) waveform(c *core.Call, ch int, sel string) error {
	if sel != "DAT2" && sel != "DESC" && sel != "ALL" {
		return c.Error(core.ErrHeader)
	}
	var ok, off, sent bool
	reply := func(size int, payload func(dst []byte) []byte) {
		head := fmt.Sprintf("C%d:WF ALL,", ch+1)
		c.RawInto(len(head)+12+size, func(dst []byte) []byte {
			return append(payload(wave.AppendBlock9(dst, head, size)), '\n')
		})
		sent = true
	}
	h.sc.WithFrame(func(f *sample.Frame) {
		if f == nil || f.Len() == 0 {
			return
		}
		ok = true
		if off = acq.TraceOf(f, ch) == nil; off {
			return
		}
		switch sel {
		case "DESC":
			d := h.wavedesc(ch, f)
			reply(len(d), func(dst []byte) []byte { return append(dst, d...) })
		default: // DAT2 (ALL treated as DAT2 for v1)
			if n, codes := h.dat2(ch, f); codes != nil {
				reply(n, codes)
			}
		}
	})
	if off {
		// A channel that is off is not sampled: it has no waveform. The factory
		// firmware sampled both always; the dialect's documents say nothing of
		// it, and a line of zeros would be taken for a signal.
		return c.Error(core.ErrSettingsConflict)
	}
	if !ok || !sent {
		// FP beyond the record: the factory firmware CRASHES here — we
		// reject instead (spec 11 §3.5 trap).
		return c.Error(core.ErrDataOutOfRange)
	}
	return nil
}

// window is WFSU's selection.
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) window() wave.Window {
	return wave.Window{First: h.wfFP, Sparse: h.wfSP, Points: h.wfNP}
}

// dat2 is how many (sparsed, windowed) 8-bit codes there are and what appends
// them, nil for a window beyond the record: signed bytes about
// the grid centre: COMM_TYPE 0 is a signed byte, and LeCroy/Siglent hosts
// read volts = code·gain − offset with codes above 127 taken as negative.
// Deep-frame scale (centred 128); roll-ring codes are half-scale and must
// be rescaled before export (spec 11 §4 code-scale trap).
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) dat2(ch int, f *sample.Frame) (n int, codes func(dst []byte) []byte) {
	var sig []uint8
	if t := acq.TraceOf(f, ch); t != nil {
		sig = t.Codes8
	}
	// A Valid>len invariant slip must not panic the VXI readout.
	sig = sig[:max(min(f.Len(), len(sig)), 0)]
	first, step, n, ok := h.window().Span(len(sig))
	if !ok {
		return 0, nil // reject at readout time; never index past the record
	}
	if !acq.HalfScale(f) {
		return n, func(dst []byte) []byte { return wave.AppendSigned8(dst, sig, first, step, n) }
	}
	return n, func(dst []byte) []byte {
		for i := range n {
			v := sig[first+i*step]
			// Legacy roll FIFO codes are half-scale, so a roll deviation d
			// represents 2·d deep codes. Double the deviation (clamped) so it
			// reads correctly under the DESC's Vdiv/25 gain (spec 11 §4). No
			// current engine path makes half-scale frames.
			dst = append(dst, uint8(min(max(128+(int(v)-128)*2, 0), 255))^0x80)
		}
		return dst
	}
}

// gain is the offset and the volts a code, at the probe tip, that frame f's
// channel ch was taken with: the settings' of now while running, a stopped
// record's own whatever is set since (taken).
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) gain(ch int, f *sample.Frame) (off, vpc float64) {
	vpc = h.probe(ch) / acq.CodesPerDiv
	if h.fe != nil {
		off, vpc = h.lv.OffsetIn(ch, h.sc.Snapshot())*h.probe(ch), h.fe.RangeV(ch&1)*vpc
	}
	t := acq.TraceOf(f, ch)
	if t == nil {
		return off, vpc
	}
	return h.taken(t, ch, off, vpc)
}

// wavedesc builds the 346-byte WAVEDESC (little-endian, COMM_ORDER=1).
// TRLC-LINKS: REQ-SDS-024
func (h *Handler) wavedesc(ch int, f *sample.Frame) []byte {
	n := f.Len()
	off, vpc := h.gain(ch, f)
	// HORIZ_OFFSET: time of sample 0 from the trigger, at its exact
	// (sub-sample) position; a record without a trigger keeps the centre.
	trig := float64(n) / 2
	if f.TriggerAt >= 0 && f.TriggerAt < float64(n) {
		trig = f.TriggerAt
	}
	d := wave.Desc{
		Template:        "DSO",
		CommType:        0, // 8-bit
		CommOrder:       1,
		WaveArray1:      descLong(n), // count × 1 byte
		WaveArrayCount:  descLong(n),
		PointsPerScreen: descLong(f.WinPoints),
		LastValid:       descLong(n - 1),
		FirstPoint:      descLong(h.wfFP),
		Sparsing:        descLong(h.wfSP),
		SegmentIndex:    descLong(h.wfSN),
		SweepsPerAcq:    1,
		VerticalGain:    float32(vpc), // WF? scale: 25 codes/div (spec 11 §4)
		VerticalOffset:  float32(off),
		MaxValue:        127,
		MinValue:        -128,
		HorizInterval:   float32(f.SampleS), // 1/SARA
		HorizOffset:     -trig * f.SampleS,
		PixelOffset:     -(float64(n) * f.SampleS / 2), // first-pixel offset
		VertUnit:        "V",
		HorUnit:         "s",
		WaveSource:      int16(ch), //nolint:gosec // G115: 0-based channel index (C1, C2)
	}
	return d.Encode()
}

// descLong is v as a WAVEDESC long field. The fields are record lengths and
// the WFSU setup values, which setWFSU bounds to 0..2^31-1.
// TRLC-LINKS: REQ-SDS-024
func descLong(v int) int32 {
	return int32(v) //nolint:gosec // G115: record lengths and WFSU values (bounded by setWFSU) fit 32 bits
}
