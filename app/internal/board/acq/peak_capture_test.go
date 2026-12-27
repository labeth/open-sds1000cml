// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/bus"
)

// peakBus is a worker's bus whose ring holds the stream's words from first on, in two
// pieces as past its wrap.
type peakBus struct {
	holdingBus
	first uint64
	words []byte
	peek  error
}

// TRLC-LINKS: REQ-SDS-035
func (b *peakBus) PeekIsolatedStream(release int) (uint64, []byte, []byte, error) {
	b.first += uint64(release / 4)
	b.words = b.words[release:]
	cut := len(b.words) / 8 * 4
	return b.first, b.words[:cut], b.words[cut:], b.peek
}

var _ interface{ bus.Bus } = (*peakBus)(nil)

// add streams n words with the extremes lo and hi on both channels.
// TRLC-LINKS: REQ-SDS-035
func (b *peakBus) add(n int, lo, hi byte) { b.words = append(b.words, peakWords(n, lo, hi)...) }

// newPeakBoard is a board whose worker's ring the test fills.
// TRLC-LINKS: REQ-SDS-010
func newPeakBoard(t *testing.T) (*Board, *drumMem, *peakBus, *switcher) {
	t.Helper()
	b, m, sw := newDrumBoard(t)
	p := &peakBus{holdingBus: holdingBus{Bus: b.panel.bus, held: -1, started: func() int { return len(m.started) }}}
	b.panel.bus = p
	b.pkRoom.look = func() error { return nil }
	return b, m, p, sw
}

// slopeOn is an edge trigger on channel ch.
// TRLC-LINKS: REQ-SDS-011
func slopeOn(ch int, slope hal.Slope) hal.TriggerSpec {
	return hal.TriggerSpec{Stages: []hal.TrigStage{{Node: hal.NodeEdge, Source: hal.Source{Kind: hal.Analog, Index: ch}, Levels: hal.Levels{Slope: slope}}}}
}

// stagePeak plans and stages peak detect at tdiv with an edge on C1.
// TRLC-LINKS: REQ-SDS-010
func stagePeak(t *testing.T, b *Board, tdiv float64, slope hal.Slope) hal.Plan {
	t.Helper()
	spec := slopeOn(0, slope)
	plan, err := b.Planner().Plan(hal.Request{Channels: []int{0, 1}, TimePerDivS: tdiv, Mode: hal.PeakDetect, PretrigFrac: .5, Trigger: &spec})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Acquirer().Configure(plan); err != nil {
		t.Fatal(err)
	}
	if err := b.Trigger().Program(spec); err != nil {
		t.Fatal(err)
	}
	return plan
}

// Every timebase from 500 us/div on has a plan of extremes with a screen of 4,000 to
// 8,192 buckets and a record that the ring holds with a second of slack.
// TRLC-LINKS: REQ-SDS-010
func TestPeakPlans(t *testing.T) {
	for _, tdiv := range []float64{500e-6, 1e-3, 2e-3, 5e-3, 10e-3, 20e-3, 50e-3} {
		p := peakPlan(hal.Request{TimePerDivS: tdiv, Mode: hal.PeakDetect})
		pp, err := planConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		if n := p.WinSamples / 2; n < 4000 || n > peakScreenWords || p.Depth < p.WinSamples {
			t.Errorf("%g s/div: %d buckets a screen, %d samples a record", tdiv, n, p.Depth)
		}
		if !pp.peaks || pp.decimLog2 < 8 || float64(uint64(1)<<pp.decimLog2)/500e6 != 2*p.SampleS || int(pp.words) != p.Depth/2 {
			t.Errorf("%g s/div: %+v of %+v", tdiv, pp, p)
		}
	}
}

// A capture is the stream's words about the crossing that the fabric marked, a pulse
// shorter than a bucket among them; the stream runs on into the next one.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035, REQ-SDS-272
func TestPeakCaptureAboutAMark(t *testing.T) {
	b, m, p, sw := newPeakBoard(t)
	plan := stagePeak(t, b, 500e-6, hal.Rising)
	im, _ := b.Images()
	if choose, ok := im.(hal.ImageChooser); !ok {
		t.Fatal("the board chooses no image")
	} else if got := choose.Choose(slopeOn(0, hal.Rising), false); len(got) != 1 || got[0] != FeatureOf(ImageStream) {
		t.Fatalf("the image chosen has %v", got)
	}
	a, ctx := b.Acquirer(), context.Background()
	if err := a.Arm(); err != nil {
		t.Fatal(err)
	}
	if sw.loaded != "stream" || p.held != 0 || len(m.modes) != 1 || !m.modes[0].Peak || !m.modes[0].Rise || m.modes[0].Fall {
		t.Fatalf("image %q, ring asked for at %d, streams %+v", sw.loaded, p.held, m.modes)
	}
	p.add(100, 100, 101)
	if _, err := a.Wait(ctx, 0); !errors.Is(err, hal.ErrTimeout) {
		t.Fatalf("ready with no trigger: %v", err)
	}
	level := b.StagedTrigger().TriggerLevel
	p.add(40000, 100, 101)
	at := p.first + uint64(len(p.words)/4)
	p.add(1, level-20, level+20) // the pulse
	p.add(20000, 100, 101)
	m.marks.RiseCount, m.marks.RiseWord = 1, uint32(at)+1
	st, err := a.Wait(ctx, 0)
	if err != nil || !st.Triggered || st.Forced {
		t.Fatalf("%+v, %v", st, err)
	}
	dst := []*sample.Frame{{}}
	if err := b.Readout().Read(ctx, hal.ReadRequest{Windows: []hal.Window{{Role: sample.Main}}}, dst, nil); err != nil {
		t.Fatal(err)
	}
	f := dst[0]
	if f.Content != sample.PeakPairs || f.Len() != plan.Depth || f.SampleS != plan.SampleS || f.WinPoints != plan.WinSamples {
		t.Fatalf("a frame of %v, %d samples of %g s, %d a screen, for %+v", f.Content, f.Len(), f.SampleS, f.WinPoints, plan)
	}
	i := int(f.TriggerAt)
	c := f.Codes8(0)
	if hi := max(c[i], c[i+1]); hi != level+20 {
		t.Errorf("the trigger point has %d, the pulse is %d", hi, level+20)
	}
	if err := a.Arm(); err != nil || len(m.modes) != 1 || m.stopped != 0 {
		t.Fatalf("the next capture: %v, %d streams, %d ended", err, len(m.modes), m.stopped)
	}
	if _, err := a.Wait(ctx, 0); !errors.Is(err, hal.ErrTimeout) {
		t.Fatalf("the crossing of the last capture triggers again: %v", err)
	}
	if err := a.Force(); err != nil {
		t.Fatal(err)
	}
	p.add(20000, 100, 101)
	if st, err := a.Wait(ctx, 0); err != nil && !errors.Is(err, hal.ErrTimeout) || st.Triggered {
		t.Fatalf("forced: %+v, %v", st, err)
	}
	p.add(20000, 100, 101)
	if st, err := a.Wait(ctx, 0); err != nil || !st.Forced || st.Triggered {
		t.Fatalf("forced: %+v, %v", st, err)
	}
	if err := a.Stop(); err != nil || m.stopped != 1 || len(p.pump) != 2 || p.pump[1] {
		t.Errorf("stopped: %v, %d streams ended, the pump was told %v", err, m.stopped, p.pump)
	}
	if err := b.Readout().Read(ctx, hal.ReadRequest{Windows: []hal.Window{{Role: sample.Main}}}, []*sample.Frame{{}}, nil); err != nil {
		t.Errorf("the stopped record: %v", err)
	}
}

// A crossing from before the capture never triggers it, however long the wait: past
// 2^31 words on (37 min at 500 us/div), where its 32-bit word is as near the stream's
// end from the other side, and past 2^32, where it is the same word again.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-272
func TestAnOldMarkNeverTriggersPeakDetect(t *testing.T) {
	b, m, p, _ := newPeakBoard(t)
	stagePeak(t, b, 500e-6, hal.Rising)
	a, ctx := b.Acquirer(), context.Background()
	if err := a.Arm(); err != nil {
		t.Fatal(err)
	}
	p.add(40000, 100, 101)
	mark := uint64(39000)
	m.marks.RiseCount, m.marks.RiseWord = 1, uint32(mark)
	look := func(end uint64) (hal.Status, error) { // the stream has run on to end
		t.Helper()
		p.first = end - uint64(len(p.words)/4)
		return a.Wait(ctx, 0)
	}
	for _, end := range []uint64{40000, 80000, mark + 1<<31 - 1, mark + 1<<31 + 1, mark + 3<<30, mark + 1<<32 - 1, mark + 1<<32 + 100, mark + 1<<33} {
		if st, err := look(end); !errors.Is(err, hal.ErrTimeout) || st.Triggered {
			t.Fatalf("%d words on: %+v, %v", end-mark, st, err)
		}
	}
	p.add(50000, 100, 101) // and a new one does
	m.marks.RiseCount, m.marks.RiseWord = 2, uint32(mark+1<<33+40000)
	if st, err := a.Wait(ctx, 0); err != nil || !st.Triggered || st.Forced {
		t.Fatalf("a new crossing: %+v, %v", st, err)
	}
}

// Peak detect says why it is not to be had, and is never another mode in silence: the
// memory, the trigger.
// TRLC-LINKS: REQ-SDS-010
func TestPeakDetectIsRefusedWithAReason(t *testing.T) {
	b, _, p, _ := newPeakBoard(t)
	ask := func(s hal.TriggerSpec) string {
		_, err := b.Planner().Plan(hal.Request{Channels: []int{0}, TimePerDivS: 1e-3, Mode: hal.PeakDetect, Trigger: &s})
		var no *hal.Refusal
		if err != nil && (!errors.As(err, &no) || no.Feature != hal.ModeRefusal) {
			t.Fatalf("refused as %v", err)
		}
		if no == nil {
			return ""
		}
		return no.Reason
	}
	if why := ask(slopeOn(0, hal.Falling)); why != "" {
		t.Errorf("an edge: %s", why)
	}
	pulse := slopeOn(0, hal.Rising)
	pulse.Stages[0].Node = hal.NodePulse
	if ask(pulse) == "" {
		t.Error("a pulse trigger is taken")
	}
	now := time.Unix(100, 0)
	b.SetLog(nil, func() time.Time { return now })
	short := errors.New("a stream needs 11 MB of memory, and the scope has 3 MB to spare")
	b.pkRoom.look = func() error { return short }
	b.pkRoom.at.Store(0)
	if why := ask(slopeOn(0, hal.Rising)); why != short.Error() {
		t.Errorf("without memory: %q", why)
	}
	// memory that went after the plan: the arm fails, and the next plan says why
	b.pkRoom.look = func() error { return nil }
	now = now.Add(2 * peakRoomEvery)
	stagePeak(t, b, 1e-3, hal.Rising)
	p.err = short
	if err := b.Acquirer().Arm(); err == nil {
		t.Error("armed without the ring")
	}
	b.pkRoom.look = func() error { return short }
	if why := ask(slopeOn(0, hal.Rising)); why != short.Error() {
		t.Errorf("after the arm that failed: %q", why)
	}
}

// A stream that lost words is started again, on the image loaded again; one that no
// capture is taken from ends before it overruns the ring.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-035
func TestPeakStreamEnds(t *testing.T) {
	b, m, p, sw := newPeakBoard(t)
	now := time.Unix(100, 0)
	b.SetLog(nil, func() time.Time { return now })
	b.SetSleep(func(time.Duration) {})
	stagePeak(t, b, 500e-6, hal.Falling)
	a, ctx := b.Acquirer(), context.Background()
	if err := a.Arm(); err != nil {
		t.Fatal(err)
	}
	p.peek = errors.New("words lost")
	if _, err := a.Wait(ctx, 0); err == nil || errors.Is(err, hal.ErrTimeout) || m.stopped != 1 {
		t.Fatalf("lost words: %v, %d streams ended", err, m.stopped)
	}
	p.peek, sw.loaded = nil, ""
	if err := a.Arm(); err != nil || sw.loaded != "stream" || len(m.modes) != 2 {
		t.Fatalf("again: %v, image %q, %d streams", err, sw.loaded, len(m.modes))
	}
	if err := a.Force(); err != nil {
		t.Fatal(err)
	}
	p.add(60000, 100, 101)
	if _, err := a.Wait(ctx, 0); !errors.Is(err, hal.ErrTimeout) {
		t.Fatal(err)
	}
	p.add(60000, 100, 101)
	if _, err := a.Wait(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if b.Platform().Service(); m.stopped != 1 {
		t.Error("the stream ended between two captures")
	}
	now = now.Add(2 * peakIdle)
	if b.Platform().Service(); m.stopped != 2 {
		t.Errorf("%d streams ended, want the idle one too", m.stopped)
	}
}

// The stream runs on while only the offset moves: a trigger in the words of the
// move and its settling counts for no capture.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-015
func TestPeakCaptureWaitsOutAnOffsetMoved(t *testing.T) {
	for _, moved := range []bool{false, true} {
		b, m, p, _ := newPeakBoard(t)
		stagePeak(t, b, 500e-6, hal.Rising)
		a, ctx := b.Acquirer(), context.Background()
		if err := a.Arm(); err != nil {
			t.Fatal(err)
		}
		look := func() bool {
			t.Helper()
			_, err := a.Wait(ctx, 0)
			if err != nil && !errors.Is(err, hal.ErrTimeout) {
				t.Fatal(err)
			}
			return err == nil
		}
		look()
		for n := uint16(1); n < 40; n++ { // a crossing every so often: until the first capture is through
			at := p.first + uint64(len(p.words)/4)
			p.add(20000, 100, 101)
			m.marks.RiseCount, m.marks.RiseWord = n, uint32(at)+1
			if look() {
				break
			}
		}
		if moved {
			b.StageOffsetDAC(0, 0x1234)
		}
		if err := a.Arm(); err != nil {
			t.Fatal(err)
		}
		if got := b.pk.settle > 0; got != moved {
			t.Errorf("offset moved %v: the next capture settles %v", moved, got)
		}
	}
}

// A zoomed window of a peak capture that is no multiple of its buckets is drawn whole,
// each word at its own time, and one that starts or ends between two words is read too.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-040
func TestPeakZoomKeepsItsTime(t *testing.T) {
	b, m, p, _ := newPeakBoard(t)
	plan := stagePeak(t, b, 500e-6, hal.Rising)
	a, ctx := b.Acquirer(), context.Background()
	if err := a.Arm(); err != nil {
		t.Fatal(err)
	}
	p.add(100, 100, 101)
	if _, err := a.Wait(ctx, 0); !errors.Is(err, hal.ErrTimeout) {
		t.Fatal(err)
	}
	level := b.StagedTrigger().TriggerLevel
	p.add(40000, 100, 101)
	at := p.first + uint64(len(p.words)/4)
	p.add(1, level-20, level+20)
	p.add(1400, 100, 101)
	p.add(1, 100, 230) // 1401 words after the trigger's
	p.add(20000, 100, 101)
	m.marks.RiseCount, m.marks.RiseWord = 1, uint32(at)
	if _, err := a.Wait(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, w := range []hal.Window{
		{StartSample: 0, Span: 2 * 1465, Points: 800},
		{StartSample: 1, Span: 2*1465 - 1, Points: 800},
		{StartSample: -601, Span: 2*1465 + 602, Points: 700},
	} {
		w.Role, w.Want = sample.RoleView(0), sample.PeakPairs
		dst := []*sample.Frame{{}}
		if err := b.Readout().Read(ctx, hal.ReadRequest{Windows: []hal.Window{w}}, dst, nil); err != nil {
			t.Errorf("%d+%d: %v", w.StartSample, w.Span, err)
			continue
		}
		f := dst[0]
		c, spike := f.Codes8(0), -1
		for i := range c {
			if c[i] == 230 {
				spike = i / 2
			}
		}
		want := int((2*1401.5 - float64(w.StartSample)) / float64(w.Span) * float64(w.Points))
		if spike < want-1 || spike > want+1 {
			t.Errorf("%d+%d in %d buckets: the pulse is in bucket %d, want %d", w.StartSample, w.Span, w.Points, spike, want)
		}
		if got, asked := float64(f.Len())*f.SampleS, float64(w.Span)*plan.SampleS; got < asked*.999 || got > asked*1.002 {
			t.Errorf("%d+%d: the frame says it is %g s long, not %g", w.StartSample, w.Span, got, asked)
		}
		if o := f.TriggerAt + float64(w.StartSample)*plan.SampleS/f.SampleS; o < -2 || o > 2 {
			t.Errorf("%d+%d: the trigger is at %g", w.StartSample, w.Span, f.TriggerAt)
		}
	}
}

// A peak capture that ran free, while the image of its trigger is due, says it was not
// triggered: a SINGLE goes on waiting for its trigger.
// TRLC-LINKS: REQ-SDS-008, REQ-SDS-010
func TestAFreePeakCaptureIsNotTriggered(t *testing.T) {
	b, _, p, _ := newPeakBoard(t)
	stagePeak(t, b, 500e-6, hal.Rising)
	b.trig.free = true
	a, ctx := b.Acquirer(), context.Background()
	if err := a.Arm(); err != nil {
		t.Fatal(err)
	}
	p.add(60000, 100, 101)
	if _, err := a.Wait(ctx, 0); !errors.Is(err, hal.ErrTimeout) {
		t.Fatal(err)
	}
	p.add(60000, 100, 101)
	if st, err := a.Wait(ctx, 0); err != nil || st.Triggered || st.Forced {
		t.Errorf("%+v, %v", st, err)
	}
}

// A slow step's mark comes from the filtered words, up to three words late: the
// trigger is the word that has the level in it.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-272
func TestAMarkFindsItsWord(t *testing.T) {
	k := peakMarks{level: 128}
	for late := range uint64(4) {
		if at := k.nearest(100+late, func(w uint64) []byte {
			if w == 100 {
				return []byte{90, 90, 160, 160}
			}
			return []byte{90, 90, 95, 95}
		}); at != 100 {
			t.Errorf("a mark %d words late: the trigger at word %d, want 100", late, at)
		}
	}
}

// With an image whose marks are of averages the board says that a glitch shorter than
// a bucket does not trigger, once that image is loaded and for a plan of extremes
// alone; with one that marks the extremes it says nothing.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-272
func TestPeakNoteIsOfTheImageInUse(t *testing.T) {
	for _, extremes := range []bool{false, true} {
		b, m, _, _ := newPeakBoard(t)
		m.extremes = extremes
		stagePeak(t, b, 500e-6, hal.Rising)
		pn, ok := b.Acquirer().(hal.PeakNoter)
		if !ok {
			t.Fatal("the board has no note on peak detect")
		}
		note := pn.PeakNote
		if n := note(); n != "" {
			t.Errorf("before the image is loaded: %q", n)
		}
		if err := b.Acquirer().Arm(); err != nil {
			t.Fatal(err)
		}
		if n := note(); (n == "") != extremes {
			t.Errorf("marks of the extremes %v: %q", extremes, n)
		}
		b.planned.peaks = false
		if n := note(); n != "" {
			t.Errorf("a plan of samples: %q", n)
		}
	}
}
