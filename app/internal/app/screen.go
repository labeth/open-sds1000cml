// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"encoding/binary"
	"fmt"
	"syscall"
	"time"
	"unsafe"

	"github.com/labeth/open-dso-core/render"
	"github.com/labeth/open-dso-core/scopeapp"
	"github.com/labeth/open-sds1000-board/lcd"
)

// lcdScreen is the device panel as the core's display loop draws it: the
// RGB565 back buffer, the afterglow layer, the page-flipped copy to fb0
// and the backlight on GPIO7.
type lcdScreen struct {
	fb            *lcd.FB
	back, persist *render.Image565
}

var _ scopeapp.Screen = (*lcdScreen)(nil)

// openLCD brings the panel up (spec 07 §1.1) and gives the board's display
// its framebuffer; an error leaves the scope running headless.
// TRLC-LINKS: REQ-SDS-168
func (c *composition) openLCD() (scopeapp.Screen, error) {
	if err := lcd.Bringup(logf); err != nil {
		return nil, err
	}
	fb, err := lcd.OpenFB()
	if err != nil {
		return nil, fmt.Errorf("lcd: %w", err)
	}
	if c.lcd != nil {
		c.lcd.Attach(fb)
	}
	logf("lcd: renderer up on /dev/fb0")
	return &lcdScreen{fb: fb, back: lcd.NewBackBuffer(), persist: lcd.NewBackBuffer()}, nil
}

// TRLC-LINKS: REQ-SDS-168
func (s *lcdScreen) Canvas() render.Canvas { return s.back }

// TRLC-LINKS: REQ-SDS-168
func (s *lcdScreen) Layer() render.Layer { return s.persist }

// TRLC-LINKS: REQ-SDS-168
func (s *lcdScreen) Present() { s.fb.Present(s.back) }

// TRLC-LINKS: REQ-SDS-168
func (s *lcdScreen) PresentRows(y0, y1 int) { s.fb.PresentRows(s.back, y0, y1) }

// TRLC-LINKS: REQ-SDS-168, REQ-SDS-221
func (s *lcdScreen) SetLight(on bool) error { return lcd.SetBacklight(on) }

var _ scopeapp.PageReader = (*lcdScreen)(nil)

// fbioGetVScreenInfo reads the driver's fb_var_screeninfo; its yoffset, at
// byte 20 of the 32-bit layout, is the row the scan-out begins at.
const (
	fbioGetVScreenInfo = 0x4600
	fbYOffset          = 20
)

// ReadShown copies the page the panel scans out into dst: the driver's word
// for which page that is, not the presenter's, over a mapping of its own that
// is read-only and gone again when it returns.
// TRLC-LINKS: REQ-SDS-168
func (s *lcdScreen) ReadShown(dst []byte) error {
	fd, err := syscall.Open("/dev/fb0", syscall.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("lcd: open /dev/fb0: %w", err)
	}
	defer func() { _ = syscall.Close(fd) }()
	var info [160]byte
	if _, _, no := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), fbioGetVScreenInfo, uintptr(unsafe.Pointer(&info[0]))); no != 0 { //nolint:gosec // the ioctl fills the fb_var_screeninfo bytes
		return fmt.Errorf("lcd: the page on show: %w", no)
	}
	const page = 2 * lcd.W * lcd.H
	at := 2 * lcd.W * int(binary.LittleEndian.Uint32(info[fbYOffset:]))
	if len(dst) != page || at%page != 0 {
		return fmt.Errorf("lcd: a page of %d bytes at byte %d", len(dst), at)
	}
	mem, err := syscall.Mmap(fd, 0, at+page, syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return fmt.Errorf("lcd: map /dev/fb0: %w", err)
	}
	copy(dst, mem[at:])
	return syscall.Munmap(mem)
}

// lcdEngine is what the display loop asks of the acquisition on this
// unit: the render tick from the board's tuning knob (as the engine's),
// the cycle's pace and quiet lock (the display shares the one core with
// arm-settle and drain), and the count of pictures put up (the status's
// lcd_frames).
type lcdEngine struct{ c *composition }

var _ scopeapp.DisplayEngine = lcdEngine{}

// RenderPeriod is the display's tick: the board's render knob.
// TRLC-LINKS: REQ-SDS-021, REQ-SDS-127
func (e lcdEngine) RenderPeriod() time.Duration {
	return time.Duration(max(e.c.acq.Tuning().RenderMs.Load(), 1)) * time.Millisecond
}

// SetDisplayPace asks each capture to take at least d.
// TRLC-LINKS: REQ-SDS-021
func (e lcdEngine) SetDisplayPace(d time.Duration) {
	if q := e.c.quiet; q != nil {
		q.SetDisplayPace(d)
	}
}

// QuietRLock holds off the cycle's load-sensitive windows while a picture
// is drawn.
// TRLC-LINKS: REQ-SDS-021
func (e lcdEngine) QuietRLock() {
	if q := e.c.quiet; q != nil {
		q.QuietRLock()
	}
}

// TRLC-LINKS: REQ-SDS-021
func (e lcdEngine) QuietRUnlock() {
	if q := e.c.quiet; q != nil {
		q.QuietRUnlock()
	}
}

// NoteLCDFrame counts a picture put up.
// TRLC-LINKS: REQ-SDS-021, REQ-SDS-127
func (e lcdEngine) NoteLCDFrame() { e.c.lcdFrames.Add(1) }
