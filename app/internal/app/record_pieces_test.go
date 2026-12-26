// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"runtime"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/sample"
)

// The longest record's waveform is in memory once while a program reads it,
// and a record a program takes is read from the scope's own, with the hold on
// it gone when it is sent (newRecordRig checks that at the end).
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-024
func TestALongRecordIsNotCopiedForAProgram(t *testing.T) {
	r := newRecordRig(t, sine)
	r.deepRecord(1)
	r.stop()
	const n = 2 << 20
	alloc := func(fn func()) uint64 {
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		fn()
		runtime.ReadMemStats(&b)
		return b.TotalAlloc - a.TotalAlloc
	}
	var reply []byte
	if got := alloc(func() { reply = r.SCPI.Exec([]byte("C1:WF? DAT2\n")) }); !raceBuild && got > n*3/2 {
		t.Errorf("a waveform of %d bytes takes %d", n, got)
	}
	const head = "C1:WF ALL,#9002097152"
	if len(reply) != len(head)+n+1 || !strings.HasPrefix(string(reply[:64]), head) || reply[len(reply)-1] != '\n' {
		t.Fatalf("the reply has %d bytes, begins %q", len(reply), reply[:32])
	}
	r.Frames.WithFrame(func(f *sample.Frame) {
		for i, c := range f.Codes8(0)[:n] {
			if reply[len(head)+i] != c^0x80 {
				t.Fatalf("sample %d is %d, sent as %d", i, c, reply[len(head)+i])
			}
		}
	})
	if two := r.SCPI.Exec([]byte("C1:WF? DESC;C1:WF? DESC\n")); strings.Count(string(two), "C1:WF ALL,#9000000346") != 2 {
		t.Errorf("two descriptions in one message: %q", two[:min(len(two), 40)])
	}
	r.deepRecord(2)
	body := r.get("/api/record.bin?sample_s=2e-9&wait_ms=20000")
	if !strings.Contains(body[:200], `"sample_s":2e-9`) || len(body) < 1_000_000 { // both channels of the screen's stretch
		t.Errorf("the record has %d bytes, begins %q", len(body), body[:min(len(body), 200)])
	}
	if s := r.Records.Stats(); s.InUse > 2 {
		t.Errorf("after it was sent: %+v", s)
	}
}
