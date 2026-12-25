// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"sync"
	"testing"
	"time"

	inst "github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-sds1000cml/app/internal/board"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// genScope is a scope whose settings are the wanted ones at once and whose
// records come when the test captures, each naming its settings.
type genScope struct {
	fakeScope
	mu    sync.Mutex
	since time.Time
}

// TRLC-LINKS: REQ-SDS-024
func (s *genScope) SetTdiv(t float64) (inst.Timebase, bool) {
	b, ok := engine.PlanTdiv(t)
	if ok {
		s.mu.Lock()
		s.stats.TdivS = b.TdivS
		s.stats.CaptureGen++
		s.mu.Unlock()
	}
	return b.Timebase(), ok
}

// TRLC-LINKS: REQ-SDS-024
func (s *genScope) Snapshot() engine.Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

// TRLC-LINKS: REQ-SDS-024
func (s *genScope) WithFrame(fn func(*sample.Frame)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(asPublished(s.frame))
}

// SincePublish is since the last capture.
// TRLC-LINKS: REQ-SDS-024
func (s *genScope) SincePublish() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.since)
}

// capture publishes a record of n points taken with the settings of now.
// TRLC-LINKS: REQ-SDS-024
func (s *genScope) capture(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.since = time.Now()
	s.frame = &sample.Frame{
		CaptureGen: s.stats.CaptureGen, SampleS: 1e-6, WinPoints: n,
		Traces: []sample.Trace{{Ch: 0, Codes8: make([]uint8, n), Valid: n}, {Ch: 1, Codes8: make([]uint8, n), Valid: n}},
	}
}

// TDIV? answers the timebase as it is, whoever set it last: a host's TDIV or
// the TIME knob turned after it, and after *RST.
// TRLC-LINKS: REQ-SDS-024
func TestTdivQueryFollowsThePanel(t *testing.T) {
	for _, set := range []string{"TDIV 1MS", "*RST"} {
		sc := &genScope{}
		h := New(sc, nil, nil, nil, nil, t.Logf)
		h.HandleLine([]byte(set))
		sc.SetTdiv(2e-3) // the panel's knob
		if got := string(h.HandleLine([]byte("TDIV?"))); got != "TDIV 2.00E-03s\n" {
			t.Errorf("%s, then the knob to 2 ms: TDIV? = %q", set, got)
		}
	}
}

// *OPC? answers once a record of the settings set before it is there, so
// what is read next is of them; a stopped scope answers at once.
// TRLC-LINKS: REQ-SDS-024
func TestOPCWaitsForTheRecordOfTheSettings(t *testing.T) {
	sc := &genScope{}
	sc.stats.Running, sc.stats.CaptureGen = true, 1
	sc.capture(100)
	fe := &fakeFE{fs: &sc.fakeScope, probe: [2]float64{1, 1}}
	h := New(sc, fe, board.New(&sc.fakeScope, fe), nil, nil, t.Logf)
	go func() {
		for sc.Snapshot().TdivS != 1e-3 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(80 * time.Millisecond)
		sc.capture(200)
	}()
	if got := string(h.HandleLine([]byte("TDIV 1MS;*OPC?;SANU?"))); got != "1\nSANU 200\n" {
		t.Errorf("after *OPC? the record is the one before the setting: %q", got)
	}
	sc.mu.Lock()
	sc.stats.Running = false
	sc.mu.Unlock()
	at := time.Now()
	if got := string(h.HandleLine([]byte("TDIV 2MS;*OPC?"))); got != "1\n" || time.Since(at) > 2*time.Second {
		t.Errorf("stopped: %q after %v", got, time.Since(at))
	}
}

// HCSU states the one hardcopy format there is and refuses others (no silent
// success for any argument), and HCSU? answers.
// TRLC-LINKS: REQ-SDS-024
func TestHCSUFixedBMP(t *testing.T) {
	h := New(&fakeScope{}, nil, nil, nil, nil, t.Logf)
	for cmd, want := range map[string]string{
		"HCSU?": "HCSU DEV,BMP\n", "HCSU DEV,BMP": "", "HCSU DEV,PNG": "Data out of range\n",
		"HCSU DEV": "Command header error\n", "HCSU PSIZE,A4": "Data out of range\n",
	} {
		if got := string(h.HandleLine([]byte(cmd))); got != want {
			t.Errorf("%s: %q, want %q", cmd, got, want)
		}
	}
}
