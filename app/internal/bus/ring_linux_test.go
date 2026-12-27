// ENGMODEL-OWNER-UNIT: FU-APP-BUS

package bus

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// ringFixture is the shared ring's file as the app maps it, and the worker's ring
// in it with keep bytes always there.
// TRLC-LINKS: REQ-SDS-035
func ringFixture(t *testing.T, keep int) (r *sharedRing, app []byte, fileBytes func() int64) {
	t.Helper()
	f, err := createSharedRing()
	if err != nil {
		t.Skip("no RAM file system here:", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	app, err = mapSharedRing(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Munmap(app) })
	r, err = newSharedRing(int(f.Fd()), 1<<20, keep, func(p unsafe.Pointer) uint32 { return uint32(uintptr(p)>>12)&0xfffff | 1<<20 }, func([]byte) {})
	if err != nil {
		t.Skip("this system locks no memory:", err)
	}
	t.Cleanup(r.b.release)
	return r, app, func() int64 {
		var st syscall.Stat_t
		if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
			t.Fatal(err)
		}
		return st.Blocks * 512
	}
}

// The ring takes its memory for a stream and gives it back after, but for the
// part that record reads use; what the worker puts there the app reads.
// TRLC-LINKS: REQ-SDS-033, REQ-SDS-035
func TestTheRingIsHeldOnlyForAStream(t *testing.T) {
	const keep = 64 << 10
	r, app, taken := ringFixture(t, keep)
	r.room = func() (int, bool) { return ringSpare + 1<<20, true } // whatever the host of the test has
	if n := taken(); n != keep {
		t.Fatalf("%d bytes taken with no stream", n)
	}
	copy(r.kept(), "record")
	for range 3 {
		b, err := r.hold()
		if err != nil {
			t.Fatal(err)
		}
		if n := taken(); len(b) != 1<<20 || n != 1<<20 {
			t.Fatalf("a stream has %d bytes, %d taken", len(b), n)
		}
		for i, p := range r.b.phys {
			if p == 0 {
				t.Fatalf("page %d has no address", i)
			}
		}
		copy(b[1<<20-6:], "stream")
		if string(app[1<<20-6:1<<20]) != "stream" {
			t.Fatal("the app does not see the stream's bytes")
		}
		if err := r.drop(); err != nil {
			t.Fatal(err)
		}
		if n := taken(); n != keep || r.b.phys[keep/pageSize] != 0 || r.b.phys[0] == 0 {
			t.Fatalf("%d bytes taken after the stream; pages at %#x, %#x", n, r.b.phys[0], r.b.phys[keep/pageSize])
		}
	}
	if !bytes.HasPrefix(app, []byte("record")) {
		t.Fatal("the kept part is lost")
	}
}

// Without the memory to spare no stream takes it, and nothing stays taken.
// TRLC-LINKS: REQ-SDS-035
func TestTheRingIsRefusedWhenMemoryIsShort(t *testing.T) {
	r, _, taken := ringFixture(t, 64<<10)
	room := ringSpare
	r.room = func() (int, bool) { return room, true }
	if _, err := r.hold(); err == nil || taken() != 64<<10 {
		t.Fatalf("%v; %d bytes taken", err, taken())
	}
	room += 1 << 20
	if _, err := r.hold(); err != nil {
		t.Fatal(err)
	}
	if n, ok := roomOf([]byte("MemTotal: 100 kB\nMemFree:  3000 kB\nCached: 9000 kB\nMapped: 5000 kB\nShmem: 1000 kB\n")); !ok || n != 6000<<10 {
		t.Errorf("room for %d bytes, %v", n, ok)
	}
	if n, ok := roomOf([]byte("MemFree: 3000000 kB\n")); n != 1<<30 || !ok { // 32 bits took it for less than none
		t.Errorf("3 GB free read as %d bytes, %v", n, ok)
	}
	if _, ok := roomOf(nil); ok {
		t.Error("nothing read, and it is known")
	}
}

// The DMA writes to no page the ring does not hold.
// TRLC-LINKS: REQ-SDS-035
func TestNoTransferIntoAPageThatIsNotHeld(t *testing.T) {
	e, cc, pg := newFakeDrainer(4096)
	ring, _ := pg.alloc(2 * pageSize)
	ring.phys[1] = 0
	e.pinned = append(e.pinned, ring)
	e.inv = func([]byte) {}
	if err := (&Dev{edma: e}).PopBytesChecked(25, ring.buf[pageSize:]); err == nil || len(cc.transfers) != 0 {
		t.Fatalf("%d transfers, %v", len(cc.transfers), err)
	}
}

// Reads of a record larger than the part of the ring that is always there come a
// part at a time, whole and in their order, raw words and buckets.
// TRLC-LINKS: REQ-SDS-033, REQ-SDS-013
func TestALargeReadComesInParts(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := os.NewFile(uintptr(fds[0]), "app")
	conn, err := net.FileConn(p)
	_ = p.Close()
	if err != nil {
		t.Fatal(err)
	}
	shared := make([]byte, workerSharedBytes)
	put := func(dst []byte, at, bucket, count uint32) []byte { // each word or bucket says its place
		for i := range count {
			w := at + i*max(bucket, 1)
			binary.LittleEndian.PutUint32(dst, w)
			if dst = dst[4:]; bucket != 0 {
				binary.LittleEndian.PutUint32(dst, bucket)
				dst = dst[4:]
			}
		}
		return dst
	}
	calls, most := 0, 0
	served := make(chan struct{})
	go func() {
		defer close(served)
		b := make([]byte, 1<<17)
		for {
			n, err := syscall.Read(fds[1], b)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil || n < workerHeader {
				return
			}
			calls++
			size := int(binary.LittleEndian.Uint16(b[12:]))<<16 | int(binary.LittleEndian.Uint16(b[14:]))
			at, bucket, count := binary.LittleEndian.Uint32(b[28:]), binary.LittleEndian.Uint32(b[32:]), binary.LittleEndian.Uint32(b[36:])
			end := workerHeader + 4
			if binary.LittleEndian.Uint16(b[8:]) == workerRecallShared {
				most = max(most, size)
				put(shared, at, bucket, count)
				binary.LittleEndian.PutUint32(b[workerHeader:], uint32(size))
			} else { // the rest fits a packet
				end = workerHeader + int(binary.LittleEndian.Uint32(b[16:]))
				put(b[workerHeader:end], at, bucket, count)
			}
			b[10], b[11] = 0, payloadInline
			binary.LittleEndian.PutUint32(b[16:], uint32(end-workerHeader))
			if _, err := syscall.Write(fds[1], b[:end]); err != nil {
				return
			}
		}
	}()
	d := &Dev{fd: -1, remote: &workerClient{conn: conn, shared: shared[:workerStreamBytes]}}
	windows := []uint32{1000, 0, 600_000, 5, 16, 200_001}
	dst := make([]byte, 4*600_000+8*200_001)
	owned, err := d.RecallIsolated(7, 9, windows, dst)
	_ = conn.Close()
	<-served
	_ = syscall.Close(fds[1])
	if !owned || err != nil {
		t.Fatal(owned, err)
	}
	want := make([]byte, len(dst))
	put(put(want, 1000, 0, 600_000), 5, 16, 200_001)
	if !bytes.Equal(dst, want) {
		t.Error("the record is not the one that was read")
	}
	if most > keepRing || calls != 3+2 {
		t.Errorf("%d calls of %d bytes at the most", calls, most)
	}
}

// While a stream runs, the ring's memory counts as there for the next one.
// TRLC-LINKS: REQ-SDS-035
func TestTheHeldRingCountsAsThere(t *testing.T) {
	need := workerStreamBytes - keepRing
	for _, c := range []struct {
		free int
		ok   bool
	}{{ringSpare, true}, {ringSpare - 1, false}} {
		room := withRing(func() (int, bool) { return c.free, true })
		if err := roomFor(need, room); (err == nil) != c.ok {
			t.Errorf("%d bytes free: %v", c.free, err)
		}
	}
}

// A worker without the shared ring makes its own only when the scope has the
// memory for it.
// TRLC-LINKS: REQ-SDS-035
func TestAPrivateRingAsksForTheMemory(t *testing.T) {
	room := workerStreamBytes + ringSpare - 1
	w := &acquisitionWorker{room: func() (int, bool) { return room, true }}
	if err := w.holdStreamRing(); err == nil || !strings.Contains(err.Error(), "MB to spare") || w.sring != nil {
		t.Fatalf("short: %v, %d bytes", err, len(w.sring))
	}
	room++
	if err := w.holdStreamRing(); err != nil || len(w.sring) != workerStreamBytes {
		t.Fatalf("enough: %v, %d bytes", err, len(w.sring))
	}
	room = 0 // it has it
	if err := w.holdStreamRing(); err != nil {
		t.Error(err)
	}
	if w.dropStreamRing(); w.sring != nil {
		t.Error("not given back")
	}
}

// What a stream takes after its start stays under what is kept to spare: the
// transcript at its longest and the garbage behind it.
// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035
func TestTheTranscriptFitsTheSpare(t *testing.T) {
	const line = 88 // bytes on the scope's 32-bit processor
	if n := workerLineCapacity * line * (100 + workerGCPercent) / 100; n > workerStreamBytes-keepRing+ringSpare {
		t.Errorf("%d bytes of transcript", n)
	}
}
