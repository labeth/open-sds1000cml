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
// runs, and puts the vendor's back. The words are kept in the first place that can
// be written (the scope's /tmp cannot), and the load is fast wherever they are.
// Where none can, the vendor's known words serve; others are not risked.
// TRLC-LINKS: REQ-SDS-005
func TestAKilledLoadsTimingIsPutBack(t *testing.T) {
	other := vendorCS3
	other.c4++                                 // another unit's
	gone := filepath.Join(t.TempDir(), "none") // as a read-only place: nothing can be written there
	for _, tc := range []struct {
		name          string
		vendor        cs3Timing
		dirs          []string
		fast, noticed bool
	}{
		{"the first place", other, []string{t.TempDir(), gone}, true, false},
		{"the second place", other, []string{gone, t.TempDir()}, true, false},
		{"no place, the known words", vendorCS3, []string{gone, gone}, true, true},
		{"no place, other words", other, []string{gone, gone}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			short, _ := fastWrite(tc.vendor)
			r := cs3Regs{make([]byte, gpmcLen)}
			if err := r.apply(tc.vendor); err != nil {
				t.Fatal(err)
			}
			noticed, ran, restored := false, false, 0
			note := cs3Notes{unkept: func(error) { noticed = true }, restored: func() { restored++ }}
			func() {
				defer func() { _ = recover() }() // killed in the load: nothing after it runs
				_, _ = r.withFastWrites(tc.dirs, note, func() error {
					ran = r.timing() == short
					panic("killed")
				})
			}()
			if ran != tc.fast || noticed != tc.noticed {
				t.Fatalf("a load at the short cycle: %v, a notice: %v; want %v, %v", ran, noticed, tc.fast, tc.noticed)
			}
			if !tc.fast {
				if r.timing() != tc.vendor {
					t.Errorf("the timing was changed to %#08x", r.timing())
				}
				return
			}
			if r.timing() != short {
				t.Fatal("the kill left no short timing: the test shows nothing")
			}
			ok, err := r.withFastWrites(tc.dirs, note, func() error {
				if r.timing() != short {
					t.Errorf("the next load at %#08x, want %#08x", r.timing(), short)
				}
				return nil
			})
			if !ok || err != nil || r.timing() != tc.vendor {
				t.Errorf("after the next load: %v %v, at %#08x, want %#08x", ok, err, r.timing(), tc.vendor)
			}
			if _, err := r.withFastWrites(tc.dirs, note, func() error { return nil }); err != nil || restored != 1 {
				t.Errorf("the log says %d times that the timing was put back, want once (%v)", restored, err)
			}
			for _, dir := range tc.dirs {
				if _, err := os.Stat(filepath.Join(dir, cs3Name)); err == nil {
					t.Error("the words are kept after the load")
				}
			}
		})
	}
	// a short timing of words nobody kept is left as it is
	short, _ := fastWrite(other)
	r := cs3Regs{make([]byte, gpmcLen)}
	if err := r.apply(short); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.withFastWrites([]string{gone}, cs3Notes{}, func() error { return nil }); ok || err == nil || r.timing() != short {
		t.Error("a load with nothing kept changed an unknown timing")
	}
}
