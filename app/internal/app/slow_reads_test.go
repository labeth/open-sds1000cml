// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/bus"
)

// A scope whose cache driver does not load reads its records word by word: it
// says so on the screen at the start, and its status as long as it runs. A
// scope that reads them as it should says neither.
// TRLC-LINKS: REQ-SDS-081, REQ-SDS-164
func TestSlowReadsAreSaid(t *testing.T) {
	const text = "Captures are slow: the fast memory reads did not start"
	for _, slow := range []bool{false, true} {
		m := &sram{signal: func(uint32, float64) float64 { return 0 }}
		r := rigOn(t, m, nullBus{}, rigImages{m: m}, func(c *composition) {
			if !slow {
				return // no bus: nothing to say of its reads
			}
			dev, err := bus.New(0)
			if err != nil {
				t.Fatal(err)
			}
			startDMA(func(func(string, ...any)) error { return errors.New("insmod: refused") }, dev)
			c.bus = dev
		})
		var st struct {
			Slow  bool `json:"slow_reads"`
			Panel struct{ Notice string }
		}
		for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if err := json.Unmarshal([]byte(r.get("/api/status")), &st); err != nil {
				t.Fatal(err)
			}
			if st.Panel.Notice == text || !slow {
				break
			}
		}
		if st.Slow != slow || (st.Panel.Notice == text) != slow {
			t.Errorf("slow reads %v: the screen says %q, the status %v", slow, st.Panel.Notice, st.Slow)
		}
	}
}
