// ENGMODEL-OWNER-UNIT: FU-APP-BUS

package bus

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// The stream ring is 8 MB of a scope that has some 20 MB to spare, and only a
// stream needs it all. So its memory is taken when a stream is about to start and
// given back when it has ended; the first keepRing bytes stay, for the reads of a
// record larger than a packet.
const keepRing = 1 << 20

// ringSpare is what must be free beside the ring's own memory before a stream
// takes it: less, and the kernel throws out what the programs here run on.
const ringSpare = 4 << 20

// madvRemove gives a range of a shared RAM file back to the system.
const madvRemove = 9

// sharedRing is the mapped ring for in-place DMA: its first keep bytes pinned
// always, the rest from hold to drop.
type sharedRing struct {
	b     *dmaBuf
	keep  int
	held  bool
	physs func(p unsafe.Pointer) uint32
	inv   func([]byte)
	room  func() (int, bool) // the memory that can be had at once; false: not known
}

// mapSharedRing maps nbytes of fd for in-place DMA, the first keep of them pinned:
// a pop whose destination lies in a pinned part is transferred there directly.
// TRLC-LINKS: REQ-SDS-035
func (d *Dev) mapSharedRing(fd, nbytes, keep int) (*sharedRing, error) {
	if d.edma == nil {
		return nil, errors.New("bus: in-place DMA needs the EDMA drain and /dev/dcinv")
	}
	pg, ok := d.edma.pg.(*pagemapPager)
	if !ok {
		return nil, errors.New("bus: no page mapper")
	}
	r, err := newSharedRing(fd, nbytes, keep, func(p unsafe.Pointer) uint32 { return physOf(pg.pm, p) }, d.edma.inv)
	if err != nil {
		return nil, err
	}
	d.edma.pinned = append(d.edma.pinned, r.b)
	prev := d.edma.closeFn
	d.edma.closeFn = func() { r.b.release(); prev() }
	return r, nil
}

// newSharedRing is the ring of nbytes in fd, its first keep bytes pinned.
// TRLC-LINKS: REQ-SDS-035
func newSharedRing(fd, nbytes, keep int, phys func(unsafe.Pointer) uint32, inv func([]byte)) (*sharedRing, error) {
	if nbytes <= 0 || nbytes%pageSize != 0 || keep%pageSize != 0 || keep > nbytes {
		return nil, fmt.Errorf("edma: shared size %d, %d kept", nbytes, keep)
	}
	buf, err := syscall.Mmap(fd, 0, nbytes, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("edma shared mmap: %w", err)
	}
	b := &dmaBuf{buf: buf, phys: make([]uint32, nbytes/pageSize), release: func() { _ = syscall.Munmap(buf) }}
	r := &sharedRing{b: b, keep: keep, physs: phys, inv: inv, room: memoryRoom}
	if err := r.pin(0, keep); err != nil {
		b.release()
		return nil, err
	}
	return r, nil
}

// pin takes the memory of the ring's bytes from..to and resolves its pages. No
// line of it may be dirty in the cache while the DMA writes (an eviction would
// overwrite the transfer): the kernel's zero fill is invalidated here, and the
// CPU only ever reads the buffer afterwards.
// TRLC-LINKS: REQ-SDS-035
func (r *sharedRing) pin(from, to int) error {
	if from == to {
		return nil
	}
	part := r.b.buf[from:to]
	if err := syscall.Mlock(part); err != nil {
		return fmt.Errorf("edma shared mlock: %w", err)
	}
	for at := from; at < to; at += pageSize {
		p := r.physs(unsafe.Pointer(&r.b.buf[at])) //nolint:gosec // G103: the page's address, looked up in /proc/self/pagemap
		if r.b.phys[at/pageSize] = p; p == 0 {
			return errors.New("edma pagemap resolve failed (need root)")
		}
	}
	r.inv(part)
	return nil
}

// hold takes the memory of the whole ring for a stream, and is the ring; an error
// when the scope has not that much to spare. It takes about 0.19 s.
// TRLC-LINKS: REQ-SDS-035
func (r *sharedRing) hold() ([]byte, error) {
	if r.held {
		return r.b.buf, nil
	}
	if err := roomFor(len(r.b.buf)-r.keep, r.room); err != nil {
		return nil, err
	}
	if err := r.pin(r.keep, len(r.b.buf)); err != nil {
		_ = r.drop()
		return nil, err
	}
	r.held = true
	return r.b.buf, nil
}

// roomFor is an error when room has not need bytes and ringSpare more.
// TRLC-LINKS: REQ-SDS-035
func roomFor(need int, room func() (int, bool)) error {
	if have, ok := room(); ok && have < need+ringSpare {
		return fmt.Errorf("a stream needs %d MB of memory, and the scope has %d MB to spare", (need+ringSpare)>>20, have>>20)
	}
	return nil
}

// RingRoom is an error when the scope has not the memory that a stream takes. ANY.
// TRLC-LINKS: REQ-SDS-035
func RingRoom() error { return roomFor(workerStreamBytes-keepRing, memoryRoom) }

// RingRoomHeld is RingRoom while a stream holds the ring's memory, which its end
// gives back before the next one starts. ANY.
// TRLC-LINKS: REQ-SDS-035
func RingRoomHeld() error { return roomFor(workerStreamBytes-keepRing, withRing(memoryRoom)) }

// withRing is room and the ring's memory.
// TRLC-LINKS: REQ-SDS-035
func withRing(room func() (int, bool)) func() (int, bool) {
	return func() (int, bool) {
		have, ok := room()
		return have + workerStreamBytes - keepRing, ok
	}
}

// kept is the part of the ring that is always there.
// TRLC-LINKS: REQ-SDS-033, REQ-SDS-035
func (r *sharedRing) kept() []byte { return r.b.buf[:r.keep:r.keep] }

// drop gives the memory of all but the kept part back. No DMA runs into it.
// TRLC-LINKS: REQ-SDS-035
func (r *sharedRing) drop() error {
	r.held = false
	clear(r.b.phys[r.keep/pageSize:])
	rest := r.b.buf[r.keep:]
	if len(rest) == 0 {
		return nil
	}
	if err := syscall.Munlock(rest); err != nil {
		return fmt.Errorf("stream ring: %w", err)
	}
	if err := syscall.Madvise(rest, madvRemove); err != nil {
		return fmt.Errorf("stream ring: its memory stays taken: %w", err)
	}
	return nil
}

// memoryRoom is the memory that can be had at once: what is free, and the page
// cache of files nobody has mapped (the programs' own code is mapped, and shared
// memory has no file to go back to).
// TRLC-LINKS: REQ-SDS-035
func memoryRoom() (int, bool) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	return roomOf(b)
}

// roomMost is the most memory roomOf tells of, in kB: a gigabyte, whose bytes an int
// of 32 bits holds.
const roomMost = 1 << 20

// roomOf is memoryRoom of a /proc/meminfo.
// TRLC-LINKS: REQ-SDS-035
func roomOf(meminfo []byte) (int, bool) {
	kb := map[string]int{}
	for sc := bufio.NewScanner(bytes.NewReader(meminfo)); sc.Scan(); {
		if f := strings.Fields(sc.Text()); len(f) > 1 {
			kb[f[0]], _ = strconv.Atoi(f[1])
		}
	}
	free, ok := kb["MemFree:"]
	return min(free+max(0, kb["Cached:"]-kb["Mapped:"]-kb["Shmem:"]), roomMost) << 10, ok
}
