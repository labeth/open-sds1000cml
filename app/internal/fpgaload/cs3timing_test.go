// ENGMODEL-OWNER-UNIT: FU-APP-FPGALOAD

package fpgaload

import (
	"os"
	"path/filepath"
	"testing"
)

// The short write cycle changes only the write fields and the gap of the
// vendor's CS3 timing (read off the scope), and leaves any other timing alone.
// TRLC-LINKS: REQ-SDS-005
func TestFastWriteChangesOnlyTheWriteFields(t *testing.T) {
	vendor := cs3Timing{c2: 0x00141400, c4: 0x10041004, c5: 0x010d141f, c6: 0x00000f80}
	got, ok := fastWrite(vendor)
	if want := (cs3Timing{c2: 0x00081400, c4: 0x06011004, c5: 0x010d081f, c6: 0x00000280}); !ok || got != want {
		t.Fatalf("got %#08x (%v), want %#08x", got, ok, want)
	}
	for _, other := range []cs3Timing{
		{c2: 0x00141400, c4: 0x10041004, c5: 0x010d101f, c6: 0x00000f80},
		{c2: 0x00141400, c4: 0x10041004, c5: 0x010d141f, c6: 0x00000280},
	} {
		if got, ok := fastWrite(other); ok || got != other {
			t.Fatalf("%#08x, not the vendor's timing, was changed", other)
		}
	}
}

// An app killed in a load leaves the port at the shift's timing: the next load
// runs, and puts the vendor's back. A timing that is no shift's is left.
// TRLC-LINKS: REQ-SDS-005
func TestAKilledLoadsTimingIsPutBack(t *testing.T) {
	vendor := cs3Timing{c2: 0x00141400, c4: 0x10041004, c5: 0x010d141f, c6: 0x00000f80}
	fast, _ := fastWrite(vendor)
	kept := filepath.Join(t.TempDir(), "timing")
	r := cs3Regs{make([]byte, gpmcLen)}
	if err := r.apply(vendor); err != nil {
		t.Fatal(err)
	}
	var atKill []byte
	load := func() error {
		if r.timing() != fast {
			t.Errorf("a load at %#08x, want %#08x", r.timing(), fast)
		}
		atKill, _ = os.ReadFile(kept)
		return nil
	}
	if ok, err := r.withFastWrites(kept, load); !ok || err != nil || r.timing() != vendor {
		t.Fatalf("%v %v, then at %#08x", ok, err, r.timing())
	}
	if _, err := os.Stat(kept); err == nil {
		t.Error("the words are kept after the load")
	}
	// killed in the load
	if err := r.apply(fast); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.withFastWrites(kept, load); ok || err == nil {
		t.Error("a load with nothing kept changed the timing")
	}
	if err := os.WriteFile(kept, atKill, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.withFastWrites(kept, load); !ok || err != nil || r.timing() != vendor {
		t.Errorf("after a killed load: %v %v, then at %#08x, want %#08x", ok, err, r.timing(), vendor)
	}
}
