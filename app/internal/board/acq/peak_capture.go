// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/bus"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// Triggered peak detect where the SRAM does not hold the screen at the full rate.
// The record's decimation averages or picks: no image writes extremes into it. The
// stream image makes them of every sample, a word {min1, min2, max1, max2} a bucket,
// and marks the trigger comparator's crossings with the word they fall in. So the
// stream runs through, into the worker's ring, and a capture is the words about a
// mark: copied out when those after it are there. The board shows it as its record,
// whose words are the envelope recall's.

const (
	// peakScreenWords bounds the buckets on the screen: above it they are longer.
	peakScreenWords = 8192
	// peakSlack is how many words a mark may lie off the word it is of, and the
	// words kept beyond those a capture needs.
	peakSlack = 64
	// peakSettle is how long after a front-end change no capture begins.
	peakSettle = frontEndSettle
	// peakRoomEvery is how long the memory's state is taken to stand.
	peakRoomEvery = time.Second
	// ringShortFor is how long a ring that a stream was refused is not asked for
	// again: a try costs captures, and an image load when the next is refused too.
	ringShortFor = 5 * time.Second
	// peakIdle ends the stream when no capture has been taken from it for this long: the
	// ring holds a second of words, and a stream that is not read overruns it.
	peakIdle = 300 * time.Millisecond
)

// streamPeeker reads the worker's stream words in place in the ring it shares with
// the app (bus.Dev.PeekIsolatedStream).
type streamPeeker interface {
	streamPumper
	streamHolder
	PeekIsolatedStream(release int) (first uint64, a, b []byte, err error)
}

// peakCapture is the stream captures are taken from (owner only).
type peakCapture struct {
	ring    streamPeeker // nil: no stream runs
	log     uint8
	marks   peakMarks
	seen    core.WordMark // the marks, as last looked at
	release int           // the bytes the next look gives back
	pre     uint64        // words of a capture before its trigger, and from it on
	post    uint64
	armed   bool
	fresh   bool   // no look since the arm
	settle  uint64 // words after the first look in which no trigger counts
	from    uint64 // the first word a trigger counts in
	found   bool   // the trigger's word is known: at
	at      uint64
	seq     uint32
	rec     []byte    // the capture's words
	looked  time.Time // the last arm or look
}

// peakRoom is whether the scope has the memory for the stream's ring, as the planner
// asks it (ANY).
type peakRoom struct {
	held atomic.Bool            // the stream runs: it has it
	at   atomic.Int64           // when it was looked at (ns); 0: look again
	why  atomic.Pointer[string] // why there is none; "": there is
	till atomic.Int64           // a stream was refused the ring: why stands until then (ns)
	look func() error           // nil: bus.RingRoom
	// heldLook is look while a stream holds the ring; nil: bus.RingRoomHeld
	heldLook func() error
}

// peakMarks is what the comparator marks.
type peakMarks struct {
	ch          int
	level, hyst uint8
	falling     bool
}

// mode is the marks' register mode, on peak words.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-272
func (k peakMarks) mode() sramcapture.StreamMarkMode {
	return sramcapture.StreamMarkMode{Rise: !k.falling, Fall: k.falling, Peak: true}
}

// peakDetectWhy is why a decimated record of trigger t (nil: not said) has no peak
// detect; "" when it has. ANY.
// TRLC-LINKS: REQ-SDS-010
func (b *Board) peakDetectWhy(t *hal.TriggerSpec) string {
	if _, ok := b.panel.bus.(streamPeeker); !ok || b.mem == nil || !b.HasImage(ImageStream) {
		return noPeakDetect
	}
	if t != nil && len(t.Stages) > 0 {
		s := &t.Stages[0]
		if s.Node != hal.NodeEdge || len(t.Stages) > 1 || s.Proto != nil || s.Gate != nil || len(s.Zones) > 0 || s.Count > 1 || s.DelayS != 0 ||
			s.Levels.Slope != hal.Rising && s.Levels.Slope != hal.Falling {
			return "at 500 us/div and slower only with an edge trigger, rising or falling"
		}
	}
	return b.ringWhy()
}

// ringWhy is why the scope has no memory for the stream's ring now, "" when it
// has: as the worker last refused it, else as the system says. ANY.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035
func (b *Board) ringWhy() string {
	if _, ok := b.panel.bus.(streamHolder); !ok || b.pkRoom.held.Load() {
		return ""
	}
	if why := b.ringRefused(); why != "" {
		return why
	}
	now := b.now().UnixNano()
	if at := b.pkRoom.at.Load(); at == 0 || now-at > int64(peakRoomEvery) || now < at {
		return b.lookRoom()
	}
	if why := b.pkRoom.why.Load(); why != nil {
		return *why
	}
	return ""
}

// ringRefused is why the worker refused the ring, for ringShortFor after it did; ""
// then. ANY.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035
func (b *Board) ringRefused() string {
	if left := b.pkRoom.till.Load() - b.now().UnixNano(); left > 0 && left <= int64(ringShortFor) {
		return *b.pkRoom.why.Load()
	}
	return ""
}

// lookRoom looks at the scope's memory now, for ringWhy too: why it is short of
// what a stream takes, "" when it is not. ANY.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035
func (b *Board) lookRoom() string {
	why := ""
	if err := b.ringRoom(); err != nil {
		why = ringReason(err)
	}
	b.pkRoom.why.Store(&why)
	b.pkRoom.at.Store(b.now().UnixNano())
	return why
}

// SetRoomLook has the memory for a stream (StreamRoom) told by look in place of
// the system (a test's scope that is short of it); set before the owner runs.
// TRLC-LINKS: REQ-SDS-035
func (b *Board) SetRoomLook(look func() error) { b.pkRoom.look = look }

// StreamRoom refuses a stream while the scope has not the memory for one; nil
// when it has, and on a board without a worker. What the worker refused stays refused
// for ringShortFor. The ring of a stream that runs counts as there: it is given back
// before the next starts. Every stream asks it before it touches anything: those of
// the ring (the roll's Stream, Peak, SOUND, the buses decoded in software) through
// TakeRing, and those the FPGA decodes, which take no ring but fill the
// worker's transcript and the app's while they run: started with less, the
// kernel ended the worker 19 s later. ANY.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035
func (b *Board) StreamRoom() error {
	if _, ok := b.panel.bus.(streamHolder); !ok {
		return nil
	}
	if b.pkRoom.held.Load() {
		look := b.pkRoom.heldLook
		if look == nil {
			look = bus.RingRoomHeld
		}
		if err := look(); err != nil {
			return hal.RefuseNow("stream", err.Error())
		}
		return nil
	}
	why := b.ringRefused() // the system's word may differ, and each try costs one
	if why == "" {
		why = b.lookRoom()
	}
	if why != "" {
		return hal.RefuseNow("stream", why)
	}
	return nil
}

// TakeRing takes the memory of the stream's ring, before the stream's image is
// loaded: a scope without it keeps the image it captures on, and says so
// (StreamRoom, and the worker's own look as it takes the memory). A peak capture's
// stream ends first, whose end gives the ring back. It is the one way to the
// ring. OWNER.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-018, REQ-SDS-035
func (b *Board) TakeRing() error {
	b.peakOff()
	h, ok := b.panel.bus.(streamHolder)
	if !ok {
		return nil
	}
	if err := b.StreamRoom(); err != nil {
		return err
	}
	if err := h.HoldIsolatedStreamRing(); err != nil {
		why := ringReason(err)
		b.pkRoom.why.Store(&why)
		b.pkRoom.at.Store(0)
		b.pkRoom.till.Store(b.now().Add(ringShortFor).UnixNano())
		return hal.RefuseNow("stream", why)
	}
	b.pkRoom.held.Store(true)
	return nil
}

// GiveRing gives the ring's memory back after a stream that ended, or did not
// start. OWNER.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035
func (b *Board) GiveRing() {
	if p, ok := b.panel.bus.(streamPumper); ok {
		if _, err := p.SetIsolatedStreamPump(false); err != nil && b.panel.writeErr != nil {
			b.panel.writeErr(err)
		}
	}
	b.pkRoom.held.Store(false)
}

// ringReason is a refusal of the ring in the user's words, whoever gave it.
// TRLC-LINKS: REQ-SDS-035
func ringReason(err error) string {
	if r, ok := hal.AsRefusal(err); ok {
		return r.Reason
	}
	return strings.TrimPrefix(err.Error(), "bus worker: ")
}

// planPeak is request r's plan of the stream's extremes with trigger t, or why there is
// none.
// TRLC-LINKS: REQ-SDS-010
func (b *Board) planPeak(r hal.Request, t *hal.TriggerSpec) (hal.Plan, error) {
	if why := b.peakDetectWhy(t); why != "" {
		return hal.Plan{}, hal.Refuse(hal.ModeRefusal, why)
	}
	plan := peakPlan(r)
	if r.Depth > plan.Depth || slices.ContainsFunc(r.Need, func(f hal.Feature) bool { return f.Accepts&plan.Content == 0 || f.MinDepth > plan.Depth }) {
		return hal.Plan{}, hal.Refuse(hal.ModeRefusal, "a tool that runs needs samples, not extremes")
	}
	return plan, nil
}

// peakPlan is the plan of a triggered peak detect at a timebase: a screen and a half
// of buckets, two samples (its extremes) each.
// TRLC-LINKS: REQ-SDS-010
func peakPlan(r hal.Request) hal.Plan {
	span := 10 * r.TimePerDivS
	log := uint8(8)
	for log < 20 && span*500e6/float64(uint64(1)<<log) > peakScreenWords {
		log++
	}
	bucketS := float64(uint64(1)<<log) / 500e6
	words := max(1, int(math.Round(span/bucketS)))
	depth := min(3*words/2, int(sramcapture.Words)/2) // the ring holds the words while the app is busy
	return hal.Plan{
		Request: r, Mode: hal.PeakDetect, SampleS: bucketS / 2, Depth: 2 * depth, AcqDecim: 1 << (log - 1), Segments: 1,
		WinSamples: 2 * words, Content: sample.ContentSetOf(sample.PeakPairs), Note: "peak detect: the extremes of every sample (stream image)",
	}
}

// PeakNote is what the trigger of a peak capture misses on the stream image in use:
// where the image marks the crossings of its averages, a pulse shorter than a
// bucket is in the picture and does not trigger. "" with an image that marks the
// extremes, on a plan of samples, and before the image is loaded. OWNER.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-272
func (a *acquirerFacet) PeakNote() string {
	b := (*Board)(a)
	if !b.planned.peaks || b.imageLoaded != ImageStream || !b.trig.caps.AverageMarks {
		return ""
	}
	return "short glitches are drawn but do not trigger"
}

// peakArm starts a capture of the staged plan; the stream runs on from the one
// before when only the trigger changed. settle: the front end
// was written, or may have been, since the last capture. OWNER,
// LONG when the image loads.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-010, REQ-SDS-035
func (b *Board) peakArm(settle bool) error {
	k, cfg := &b.pk, b.staged()
	marks := peakMarks{ch: int(cfg.TriggerChannel & 1), level: cfg.TriggerLevel, hyst: cfg.TriggerHysteresis, falling: cfg.Falling}
	if k.ring != nil && (k.log != cfg.DecimationLog2 || b.now().Sub(k.looked) > peakIdle) {
		b.peakOff()
	}
	switch {
	case k.ring == nil:
		if err := b.peakStream(*cfg, marks); err != nil {
			return err
		}
	case marks != k.marks:
		if err := b.mem.SetStreamMarks(marks.ch, marks.level, marks.hyst, marks.mode()); err != nil {
			return err
		}
		k.marks = marks
	}
	k.pre, k.post = uint64(cfg.PreWords), uint64(cfg.PostWords)
	k.armed, k.fresh, k.found, k.settle, k.looked = true, true, false, 0, b.now()
	if settle {
		k.settle = uint64(peakSettle.Seconds() * 500e6 / float64(uint64(1)<<k.log))
	}
	return nil
}

// peakStream starts the stream of peak words with marks.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035
func (b *Board) peakStream(cfg sramcapture.Config, marks peakMarks) error {
	ring, ok := b.panel.bus.(streamPeeker)
	if !ok {
		return hal.Refuse("peak detect", noPeakDetect)
	}
	if err := b.TakeRing(); err != nil {
		return hal.Refuse(hal.ModeRefusal, ringReason(err))
	}
	if b.imageLoaded != ImageStream || b.stream.reload {
		b.stream.reload = false
		if err := b.loadFresh(ImageStream); err != nil {
			b.GiveRing()
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	scfg := sramcapture.Config{
		Source: sramcapture.ADC, DecimationLog2: cfg.DecimationLog2, PreWords: sramcapture.Words - 17, PostWords: 17, Normal: true,
		TriggerChannel: cfg.TriggerChannel, TriggerLevel: cfg.TriggerLevel, TriggerHysteresis: cfg.TriggerHysteresis,
	}
	err := b.StartCapture(ctx, func(ctx context.Context) error { return b.mem.StartStreamMarked(ctx, scfg, marks.mode()) })
	if err == nil {
		b.pk = peakCapture{ring: ring, log: cfg.DecimationLog2, marks: marks, seq: b.pk.seq, rec: b.pk.rec}
		if _, err = ring.SetIsolatedStreamPump(true); err == nil {
			return nil
		}
	}
	b.pk.ring = ring
	b.peakOff()
	return err
}

// peakOff ends the stream; the last capture stays. Nothing runs: nothing is done.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-035
func (b *Board) peakOff() {
	k := &b.pk
	if k.ring == nil {
		return
	}
	if _, err := k.ring.SetIsolatedStreamPump(false); err != nil && b.panel.writeErr != nil {
		b.panel.writeErr(err)
	}
	k.ring, k.armed = nil, false
	ctx, cancel := context.WithTimeout(context.Background(), haltTimeout)
	if err := b.mem.StopStream(ctx); err != nil && b.panel.writeErr != nil {
		b.panel.writeErr(err)
	}
	cancel()
	b.pkRoom.held.Store(false)
}

// peakRest ends a stream that no capture is taken from any more (STOP on a capture that
// was whole already). OWNER.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035
func (b *Board) peakRest() {
	if k := &b.pk; k.ring != nil && !k.armed && b.now().Sub(k.looked) > peakIdle {
		b.peakOff()
	}
}

// peakLook looks at the stream once: the capture's metadata, Ready when it is there.
// A stream that lost words is ended; the next arm starts one on the image loaded
// again.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-010, REQ-SDS-272
func (b *Board) peakLook() (sramcapture.Metadata, error) {
	k := &b.pk
	if k.ring == nil || !k.armed {
		return sramcapture.Metadata{}, errors.New("no peak capture is armed")
	}
	k.looked = b.now()
	first, x, y, err := k.ring.PeekIsolatedStream(k.release)
	k.release = 0
	if err != nil {
		b.peakOff()
		b.stream.reload = true
		return sramcapture.Metadata{}, fmt.Errorf("the peak stream: %w", err)
	}
	end := first + uint64((len(x)+len(y))/4)
	if k.fresh {
		k.fresh, k.from = false, end+k.settle
	}
	from := max(k.from, first+k.pre+peakSlack)
	word := func(at uint64) []byte { // of the ring, in its two pieces
		o := int(at-first) * 4 //nolint:gosec // G115: inside the ring
		if o < len(x) {
			return x[o : o+4]
		}
		return y[o-len(x):][:4]
	}
	switch {
	case k.found:
	case b.forced || b.trig.free:
		k.at, k.found = max(end, from), true
		k.seen.Unwatched() // this capture does not look at the marks
	default:
		if err := b.peakTrigger(from, end, word); err != nil {
			return sramcapture.Metadata{}, err
		}
	}
	keep := end - min(end, k.pre+2*peakSlack)
	if k.found {
		keep = k.at - k.pre - peakSlack
	}
	if keep > first && keep <= end {
		k.release = int(keep-first) * 4 //nolint:gosec // G115: inside the ring
	}
	if !k.found || end < k.at+k.post+peakSlack {
		return sramcapture.Metadata{Running: true, Triggered: k.found && !b.forced && !b.trig.free}, nil
	}
	if !b.forced && !b.trig.free {
		k.at = k.marks.nearest(k.at, word)
	}
	k.rec = k.rec[:0]
	for at := k.at - k.pre; at < k.at+k.post; at++ {
		k.rec = append(k.rec, word(at)...)
	}
	k.armed = false
	k.seq++
	return sramcapture.Metadata{
		Peaks: true, Ready: true, Frozen: true, Triggered: !b.forced && !b.trig.free, HasRecordIdentity: true, RecordID: k.seq, EventEpoch: math.MaxUint32,
		Length: uint32(k.pre + k.post), TriggerIndex: uint32(k.pre), //nolint:gosec // G115: a record's words
		Decimation: 1 << (k.log - 1), SampleRateHz: 1 / b.armedPlan.SampleS, SampleBits: 8, SamplesPerWord: 2, Revision: 11,
	}, nil
}

// peakTrigger takes the newest mark when it was made since the look before and lies at
// word from or after: the capture's trigger. Marks that come too fast to be read are crossings in every bucket or two:
// the first bucket that has the level in it is the trigger then.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-272
func (b *Board) peakTrigger(from, end uint64, word func(uint64) []byte) error {
	k := &b.pk
	r, err := b.mem.StreamMarks()
	if errors.Is(err, sramcapture.ErrMarksChanging) {
		for at := from; at < end; at++ {
			if k.marks.in(word(at)) {
				k.at, k.found = at, true
				return nil
			}
		}
		return nil
	}
	if err != nil {
		return err
	}
	count, w := r.RiseCount, r.RiseWord
	if k.marks.falling {
		count, w = r.FallCount, r.FallWord
	}
	if at, made := k.seen.Look(count, w, end); made > 0 && at >= from {
		k.at, k.found = at, true
	}
	return nil
}

// in reports whether word w's extremes on the marks' channel have the level between
// them.
// TRLC-LINKS: REQ-SDS-010
func (k peakMarks) in(w []byte) bool { return w[k.ch] <= k.level && w[2+k.ch] >= k.level }

// nearest is the word next to at that has the level in it: a mark and its word come
// through the fabric apart, up to three words (the marks are of the filtered words). at itself when none has.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-272
func (k peakMarks) nearest(at uint64, word func(uint64) []byte) uint64 {
	for _, d := range [...]int64{0, -1, 1, -2, 2, -3, 3} {
		if w := uint64(int64(at) + d); k.in(word(w)) { //nolint:gosec // G115: a word or two about one in the ring
			return w
		}
	}
	return at
}

// peakWindow is the live window of a peak capture as ScreenWindow's.
// TRLC-LINKS: REQ-SDS-010
func (b *Board) peakWindow(req hal.ScreenRequest) hal.Window {
	m := b.rec
	offset, words, bucket := uint32(0), m.Length, uint32(1)
	if !req.Record {
		pre := max(req.PreRoom, 0)
		offset, words = LiveSRAMWindowPre(m, b.armedPlan.WinSamples, req.PosFrac, pre)
		if req.Envelope {
			var n uint32
			if n, offset, words = EnvelopeWindow(offset, words, uint32(sramcapture.EnvelopeBuckets), m.Length, uint32(pre/2)); n != 0 { //nolint:gosec // G115: a sample offset within the record
				bucket = n
			}
		}
	}
	return hal.Window{
		Role: sample.Main, StartSample: 2 * (int64(offset) - int64(m.TriggerIndex)), Span: 2 * int64(words),
		Points: int(words / bucket), Want: sample.PeakPairs,
	}
}

// peakRead reads req's windows of the last peak capture into dst: extremes, whatever
// the buckets; samples are refused, there are none.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-040
func (b *Board) peakRead(req hal.ReadRequest, dst []*sample.Frame) error {
	m := b.rec
	for i, w := range req.Windows {
		if w.Span == 0 && w.Role == sample.Main {
			chans := w.Channels
			w = b.peakWindow(hal.ScreenRequest{Record: true})
			w.Channels = chans
		}
		if w.Want != sample.PeakPairs {
			return hal.Refuse("samples", "a peak detect record holds extremes only")
		}
		if w.Points <= 0 {
			w.Points = int(w.Span / 2)
		}
		// the words the window touches, of two samples each
		from := w.StartSample + 2*int64(m.TriggerIndex)
		at := from / 2
		words := (from+w.Span+1)/2 - at
		if from < 0 || w.Span <= 0 || at+words > int64(m.Length) {
			return hal.Refuse("readout window", fmt.Sprintf("samples %d+%d from the trigger lie outside the record", w.StartSample, w.Span))
		}
		w.Points = min(w.Points, int(words))
		w.StartSample, w.Span = 2*(at-int64(m.TriggerIndex)), 2*words
		n := int(words) / w.Points // words a bucket, some of them one more when they do not come out even
		f := dst[i]
		if len(f.Traces) != 0 && f.Len() != 2*w.Points {
			return ErrShortRead
		} else if len(f.Traces) == 0 {
			*f = *RecordFrame(2 * w.Points)
		}
		c := [2][]uint8{f.Codes8(0), f.Codes8(1)}
		for j := range w.Points {
			q0, q1 := int(at)+j*int(words)/w.Points, int(at)+(j+1)*int(words)/w.Points
			for ch := range 2 {
				lo, hi := uint8(255), uint8(0)
				for q := q0; q < q1; q++ {
					v := b.pk.rec[4*q:]
					lo, hi = min(lo, v[ch]), max(hi, v[2+ch])
				}
				c[ch][2*j], c[ch][2*j+1] = lo, hi
			}
		}
		b.calibrateEnvelope(f, sramcapture.Metadata{Decimation: 1}, uint32(n), nil, nil) //nolint:gosec // G115: a record's words
		for ch := range 2 {
			f.Traces[ch].Precision = nil // a pair is codes
			OrderEnvelopeHead(c[ch], nil)
			OrderEnvelope(c[ch], nil)
			f.Traces[ch].Valid = f.Len()
		}
		b.stateFrame(f, sized{on: true, w: w, bucket: 2 * n, fabric: true})
		more := float64(words) / float64(n*w.Points) // a bucket's mean length, in n words
		f.SampleS *= more
		f.TriggerAt /= more
		f.WinPoints = int(math.Round(float64(f.WinPoints) / more))
		f.Cond.Filter = "peak detect: the extremes of every sample"
		f.Traces = keepChannels(f.Traces, w.Channels)
	}
	return nil
}

// ringRoom is why the scope has no memory for the stream's ring.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035
func (b *Board) ringRoom() error {
	if b.pkRoom.look != nil {
		return b.pkRoom.look()
	}
	return bus.RingRoom()
}
