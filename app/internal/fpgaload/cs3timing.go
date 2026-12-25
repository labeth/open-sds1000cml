// ENGMODEL-OWNER-UNIT: FU-APP-FPGALOAD

package fpgaload

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// The MAX V port's chip select (CS3) runs at the vendor's timing: a write
// cycle of 20 GPMC clocks (10 ns each) and a 15-clock gap after every
// access. Each of an image's three million port writes took 430 ns; with a
// write cycle of 8 and a gap of 2 one takes 280 ns, where the interconnect
// sets the floor (a gap of 0 is no faster). A shift runs at that timing
// (fastWrite) and puts the vendor's back after; the read fields stay as
// they are.
const (
	gpmcPhys      = 0x50000000
	gpmcLen       = 4096
	cs3Config2    = 0x60 + 3*0x30 + 4  // CSWROFFTIME 20:16
	cs3Config4    = 0x60 + 3*0x30 + 12 // WEONTIME 19:16, WEOFFTIME 28:24
	cs3Config5    = 0x60 + 3*0x30 + 16 // WRCYCLETIME 12:8
	cs3Config6    = 0x60 + 3*0x30 + 20 // CYCLE2CYCLEDELAY 11:8
	fastWrCycle   = 8                  // clocks: WE low 1..6, data held 2 more
	fastWEOn      = 1
	fastWEOff     = 6
	fastCSWrOff   = 8
	fastGap       = 2
	vendorWrCycle = 20 // what the vendor programs (checked before changing it)
	vendorGap     = 15
)

// cs3Timing is the timing words of CS3 a shift changes.
type cs3Timing struct{ c2, c4, c5, c6 uint32 }

// field sets bits [shift, shift+width) of w to v.
// TRLC-LINKS: REQ-SDS-005
func field(w uint32, shift, width uint, v uint32) uint32 {
	m := uint32(1)<<width - 1
	return w&^(m<<shift) | (v&m)<<shift
}

// fastWrite is t with the short write cycle; ok is false when t is not the
// timing it was made for (the write cycle the vendor sets), and it is left.
// TRLC-LINKS: REQ-SDS-005
func fastWrite(t cs3Timing) (cs3Timing, bool) {
	if t.c5>>8&31 != vendorWrCycle || t.c6>>8&15 != vendorGap {
		return t, false
	}
	t.c2 = field(t.c2, 16, 5, fastCSWrOff)
	t.c4 = field(t.c4, 16, 4, fastWEOn)
	t.c4 = field(t.c4, 24, 5, fastWEOff)
	t.c5 = field(t.c5, 8, 5, fastWrCycle)
	t.c6 = field(t.c6, 8, 4, fastGap)
	return t, true
}

// cs3Regs is the GPMC register block mapped through /dev/mem.
type cs3Regs struct{ m []byte }

// TRLC-LINKS: REQ-SDS-005
func (r cs3Regs) get(off int) uint32 { return binary.LittleEndian.Uint32(r.m[off:]) }

// TRLC-LINKS: REQ-SDS-005
func (r cs3Regs) set(off int, v uint32) { binary.LittleEndian.PutUint32(r.m[off:], v) }

// TRLC-LINKS: REQ-SDS-005
func (r cs3Regs) timing() cs3Timing {
	return cs3Timing{r.get(cs3Config2), r.get(cs3Config4), r.get(cs3Config5), r.get(cs3Config6)}
}

// apply writes t and reads it back.
// TRLC-LINKS: REQ-SDS-005
func (r cs3Regs) apply(t cs3Timing) error {
	r.set(cs3Config2, t.c2)
	r.set(cs3Config4, t.c4)
	r.set(cs3Config5, t.c5)
	r.set(cs3Config6, t.c6)
	if got := r.timing(); got != t {
		return fmt.Errorf("cs3 timing reads %#08x after writing %#08x", got, t)
	}
	return nil
}

// withFastWrites runs load with CS3's short write cycle and puts the
// vendor's timing back after. ok is false, and load did not run, when the
// timing could not be changed (err says why). logf (nil: none) hears once that
// the vendor's words cannot be kept.
// TRLC-LINKS: REQ-SDS-005
func withFastWrites(logf func(string, ...any), load func() error) (ok bool, err error) {
	f, err := os.OpenFile("/dev/mem", os.O_RDWR|syscall.O_SYNC, 0)
	if err != nil {
		return false, fmt.Errorf("open: %w", err)
	}
	defer func() { _ = f.Close() }()
	m, err := syscall.Mmap(int(f.Fd()), gpmcPhys, gpmcLen, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return false, fmt.Errorf("mmap: %w", err)
	}
	defer func() { _ = syscall.Munmap(m) }()
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return cs3Regs{m}.withFastWrites(cs3Dirs, cs3Notes{unkept: func(err error) {
		unkeptNote.Do(func() {
			logf("fpgaload: the CS3 timing cannot be kept in a file for the next start (%v); the loads stay fast, and a timing left short by a kill is known by its words", err)
		})
	}, restored: func() {
		logf("fpgaload: the CS3 timing was left short by a load that was killed; the vendor's is put back")
	}}, load)
}

// cs3Dirs are where a shift keeps the vendor's timing words while it runs at its
// own, the first that takes them. An app killed in one leaves the port at the
// shift's timing, which nothing but a power cycle would end: the next load finds
// the words here. The scope's /tmp is on its read-only root; its /dev is a RAM
// file system, which lives as long as the timing does (the worker's shared ring
// is made in the same places, bus.createSharedRing).
var cs3Dirs = []string{"/dev/shm", "/dev"}

const cs3Name = ".open-dso-cs3-timing"

// vendorCS3 is the vendor's timing read off the scope: a short one a killed load
// left of it is known without the file.
var vendorCS3 = cs3Timing{c2: 0x00141400, c4: 0x10041004, c5: 0x010d141f, c6: 0x00000f80}

// unkeptNote has the log say once that no file could be kept.
var unkeptNote sync.Once

// cs3Notes hear what withFastWrites meets: that no file could be kept, and that
// it put back the vendor's timing an earlier, killed load had left short.
type cs3Notes struct {
	unkept   func(error)
	restored func()
}

// withFastWrites is withFastWrites on the registers r, the vendor's words kept
// in the first of dirs that takes them meanwhile. Where none does, note.unkept
// hears why; the load is still fast when the words are vendorCS3, which the next load
// can put back without a file, and is not run when they are not.
// TRLC-LINKS: REQ-SDS-005
func (r cs3Regs) withFastWrites(dirs []string, note cs3Notes, load func() error) (ok bool, err error) {
	vendor, left := r.timing(), false
	fast, ok := fastWrite(vendor)
	if !ok {
		var old cs3Timing
		if old, left = leftFast(dirs, vendor); !left {
			return false, fmt.Errorf("cs3 timing %#08x is not the vendor's", vendor)
		}
		vendor, fast = old, vendor // a killed load's: the vendor's after this one
	} else if err := keepTiming(dirs, vendor); err != nil {
		if vendor != vendorCS3 {
			return false, fmt.Errorf("cs3 timing not kept: %w", err)
		}
		note.unkept(err)
	}
	if err := r.apply(fast); err != nil {
		_ = r.apply(vendor)
		return false, err
	}
	err = load()
	switch e := r.apply(vendor); {
	case e == nil:
		if left {
			note.restored()
		}
		for _, dir := range dirs { // one left behind names the vendor's words all the same
			_ = os.Remove(filepath.Join(dir, cs3Name))
		}
	case err == nil:
		err = e
	}
	return true, err
}

// keepTiming keeps t in the first of dirs that takes it.
// TRLC-LINKS: REQ-SDS-005
func keepTiming(dirs []string, t cs3Timing) error {
	var errs error
	for _, dir := range dirs {
		err := os.WriteFile(filepath.Join(dir, cs3Name), fmt.Appendf(nil, "%x %x %x %x\n", t.c2, t.c4, t.c5, t.c6), 0o600)
		if err == nil {
			return nil
		}
		errs = errors.Join(errs, err)
	}
	return errs
}

// leftFast is the vendor's timing, kept in one of dirs or vendorCS3, when now is
// the one a shift makes of it, left by an app that was killed in a load.
// TRLC-LINKS: REQ-SDS-005
func leftFast(dirs []string, now cs3Timing) (cs3Timing, bool) {
	for _, dir := range dirs {
		b, err := os.ReadFile(filepath.Join(dir, cs3Name)) //nolint:gosec // G304: the app's own file
		if err != nil {
			continue
		}
		var t cs3Timing
		if _, err := fmt.Sscanf(string(b), "%x %x %x %x", &t.c2, &t.c4, &t.c5, &t.c6); err != nil {
			continue
		}
		if fast, ok := fastWrite(t); ok && fast == now {
			return t, true
		}
	}
	fast, ok := fastWrite(vendorCS3)
	return vendorCS3, ok && fast == now
}
