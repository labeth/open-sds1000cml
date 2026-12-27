// ENGMODEL-OWNER-UNIT: FU-APP-BUS

package bus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

type workerFake struct {
	active, remaining, writes atomic.Int32
	sequence                  uint32
	slow                      atomic.Int64 // ns the next register read takes
}

// TRLC-LINKS: REQ-SDS-013
func (f *workerFake) Read(plane uint8, sel uint16) (uint16, error) {
	if plane == 3 {
		return sel ^ 0x55, nil
	}
	time.Sleep(time.Duration(f.slow.Swap(0)))
	switch sel {
	case 0:
		return sramcapture.FabricID, nil
	case 13:
		return 10, nil
	case 14:
		return sramcapture.QualifiedMapID, nil
	case 57:
		return uint16(f.active.Load()), nil
	case 58, 62:
		return 0, nil
	case 61:
		return 7, nil
	case 63:
		return 0x4501, nil
	case 73:
		return 0x5201, nil
	case 74:
		return 0x4503, nil
	case 75:
		return uint16(min(f.remaining.Load(), 512)), nil
	}
	return 0, fmt.Errorf("unexpected fake read %d", sel)
}

// TRLC-LINKS: REQ-SDS-013
func (f *workerFake) RawWrite(sel, value uint16) error {
	f.writes.Add(1)
	if sel == 57 {
		f.active.Store(int32(value))
	}
	return nil
}

// TRLC-LINKS: REQ-SDS-013
func (f *workerFake) Write(_ uint8, sel, value uint16) error { return f.RawWrite(sel, value) }

// TRLC-LINKS: REQ-SDS-013
func (f *workerFake) FastDrain() bool { return true }

// TRLC-LINKS: REQ-SDS-013
func (f *workerFake) PopBytesChecked(sel uint16, dst []byte) error {
	if len(dst) > workerPayload { // as the worker
		return errors.New("fake pop too long")
	}
	if sel == 25 {
		for i := range dst {
			dst[i] = byte(i + 17)
		}
		return nil
	}
	if sel != 59 || len(dst)%32 != 0 {
		return errors.New("bad fake pop")
	}
	for i := 0; i < len(dst); i += 32 {
		e := sramcapture.DecodedEvent{Epoch: 7, Sequence: f.sequence, Sample: 0xfffffff0 + uint64(f.sequence)*4, Kind: sramcapture.EventData, Protocol: 9, Value: f.sequence & 255, Valid: true}
		if err := sramcapture.MarshalEvent(e, dst[i:i+32]); err != nil {
			return err
		}
		f.sequence++
	}
	f.remaining.Add(-int32(len(dst) / 32))
	return nil
}

// sharedReply is the reply area as the worker maps it and as the app does: two
// maps of one file, as two processes have them.
// TRLC-LINKS: REQ-SDS-013
func sharedReply(tb testing.TB) (worker, app []byte) {
	tb.Helper()
	f, err := createSharedRing()
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	shared, err := mapSharedRing(f)
	if err != nil {
		tb.Fatal(err)
	}
	if worker, err = mapReply(int(f.Fd())); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _, _ = syscall.Munmap(shared), syscall.Munmap(worker) })
	return worker, shared[workerStreamBytes:]
}

// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func workerFixture(tb testing.TB) (*Dev, *workerFake) {
	tb.Helper()
	f := &workerFake{}
	capture, err := sramcapture.New(f)
	if err != nil {
		tb.Fatal(err)
	}
	w := &acquisitionWorker{bus: f, capture: capture, ring: make([]byte, workerQueueEvents*32)}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET, 0)
	if err != nil {
		tb.Fatal(err)
	}
	p := os.NewFile(uintptr(fds[0]), "worker-test")
	conn, err := net.FileConn(p)
	_ = p.Close()
	if err != nil {
		tb.Fatal(err)
	}
	var area []byte
	w.reply, area = sharedReply(tb)
	done := make(chan error, 1)
	go func() { done <- w.serve(fds[1]); _ = syscall.Close(fds[1]) }()
	d := &Dev{fd: -1, remote: &workerClient{conn: conn, fast: true, reply: area}}
	tb.Cleanup(func() {
		_ = d.RawWrite(57, 0)
		_ = conn.Close()
		select {
		case err := <-done:
			if err != nil {
				tb.Logf("worker serve ended: %v", err)
			}
		case <-time.After(3 * time.Second):
			tb.Error("worker did not stop after peer closed")
		}
	})
	return d, f
}

// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013, REQ-SDS-033
func TestWorkerDrainsWhileClientIsIdleAndServesRetainedBytes(t *testing.T) {
	d, f := workerFixture(t)
	f.remaining.Store(2000)
	if err := d.RawWrite(57, 1); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Second)
	for f.remaining.Load() != 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if f.remaining.Load() != 0 {
		t.Fatal("ingestion depended on client requests")
	}
	raw := make([]byte, workerPayload)
	if err := d.PopBytesChecked(25, raw); err != nil {
		t.Fatal(err)
	}
	for i, v := range raw {
		if v != byte(i+17) {
			t.Fatal("retained IPC data changed", i)
		}
	}
	capture, err := sramcapture.New(d)
	if err != nil {
		t.Fatal(err)
	}
	storage := make([]sramcapture.DecodedEvent, 512)
	sequence := uint32(0)
	for sequence < 2000 {
		events, err := capture.ReadDecodedEventsInto(7, storage)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) == 0 {
			t.Fatal("lost queued events")
		}
		for _, event := range events {
			if event.Sequence != sequence || event.Sample != 0xfffffff0+uint64(sequence)*4 {
				t.Fatal("event ordering/timestamp", event)
			}
			sequence++
		}
	}
	if _, err := capture.ReadDecodedEventsInto(8, storage); err == nil {
		t.Fatal("stale epoch accepted")
	}
	if _, err := d.Read(1, 59); err == nil {
		t.Fatal("competing event consumer accepted")
	}
	if err := d.RawWrite(76, 1); err == nil {
		t.Fatal("competing FIFO reservation accepted")
	}
	if v, err := d.Read(3, 0x14); err != nil || v != 0x41 {
		t.Fatal("panel/control read failed", v, err)
	}
}

// TRLC-LINKS: REQ-SDS-013
func TestWorkerRejectsOversizedAndForbiddenRequests(t *testing.T) {
	f := &workerFake{}
	w := &acquisitionWorker{bus: f}
	var request [workerHeader]byte
	binary.LittleEndian.PutUint16(request[8:10], workerWrite)
	request[10] = 3
	binary.LittleEndian.PutUint16(request[12:14], CS3ConfigPort)
	w.handle(request[:])
	if w.response[10] != 1 || f.writes.Load() != 0 {
		t.Fatal("configuration write escaped guard")
	}
	binary.LittleEndian.PutUint16(request[8:10], workerPop)
	binary.LittleEndian.PutUint32(request[16:20], workerPayload+2)
	w.handle(request[:])
	if w.response[10] != 1 {
		t.Fatal("oversized request accepted")
	}
}

// TRLC-LINKS: REQ-SDS-013
func TestWorkerRingWrapAndOverflowAreExplicit(t *testing.T) {
	f := &workerFake{}
	f.active.Store(1)
	f.remaining.Store(3)
	c, err := sramcapture.New(f)
	if err != nil {
		t.Fatal(err)
	}
	w := &acquisitionWorker{bus: f, capture: c, active: true, epoch: 7, head: workerQueueEvents - 1, ring: make([]byte, workerQueueEvents*32)}
	w.pump()
	if w.fault != nil || w.count != 3 {
		t.Fatal(w.fault, w.count)
	}
	var req [workerHeader]byte
	binary.LittleEndian.PutUint16(req[8:10], workerEvents)
	binary.LittleEndian.PutUint32(req[16:20], 96)
	binary.LittleEndian.PutUint32(req[20:24], 7)
	if n := w.handle(req[:]); n != workerHeader+96 || w.response[10] != 0 {
		t.Fatal("wrapped batch", n)
	}
	for i := range 3 {
		e, err := sramcapture.ParseDecodedEvent(w.response[workerHeader+i*32 : workerHeader+(i+1)*32])
		if err != nil || e.Sequence != uint32(i) {
			t.Fatal(e, err)
		}
	}
	w.count = workerQueueEvents
	f.remaining.Store(1)
	w.pump()
	if w.fault == nil || !strings.Contains(w.fault.Error(), "overflow") {
		t.Fatal("queue overflow hidden")
	}
	for got := 0; got < workerQueueEvents; {
		n := w.handle(req[:])
		if w.response[10] != 0 || n == workerHeader {
			t.Fatalf("%d of the %d events read before the overflow were handed out, then %q", got, workerQueueEvents, w.response[workerHeader:n])
		}
		got += (n - workerHeader) / 32
	}
	w.handle(req[:])
	if w.response[10] != 1 {
		t.Fatal("failed transcript looked complete")
	}
}

// A queue that overflowed before the transcript was switched on holds the older
// events: they come first, then one loss with every event that found no room.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestQueueOverflowIsCountedAfterTheQueue(t *testing.T) {
	f := &workerFake{}
	f.active.Store(1)
	c, err := sramcapture.New(f)
	if err != nil {
		t.Fatal(err)
	}
	w := &acquisitionWorker{bus: f, capture: c, active: true, epoch: 7, ring: make([]byte, workerQueueEvents*32)}
	const more = 1000
	for left := workerQueueEvents + more; left > 0; left -= 100 {
		f.remaining.Store(int32(min(left, 100)))
		for n := 0; f.remaining.Load() > 0; n++ {
			if n == 1000 {
				t.Fatalf("the events after an overflow are not read: %d wait", f.remaining.Load())
			}
			w.pump()
		}
	}
	var req [workerHeader]byte
	binary.LittleEndian.PutUint16(req[8:10], workerLineMode)
	binary.LittleEndian.PutUint32(req[12:16], 0)
	binary.LittleEndian.PutUint16(req[14:16], 10)
	w.handle(req[:])
	if w.response[10] != 0 || w.lines == nil {
		t.Fatalf("line mode: %q", w.response[workerHeader:workerHeader+60])
	}
	if w.lines.Units != workerQueueEvents || w.lines.Lost != more {
		t.Fatalf("%d units and %d lost, want %d and %d", w.lines.Units, w.lines.Lost, workerQueueEvents, more)
	}
	if last := w.lines.At(w.lines.Next() - w.lines.Base() - 1); !strings.HasPrefix(last.Note, "LOST") {
		t.Fatalf("the loss is not after the events queued before it: the last line is %+v", last)
	}
}

// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func TestWorkerDisconnectNeverFallsBackToParentFD(t *testing.T) {
	d, _ := workerFixture(t)
	_ = d.remote.conn.Close()
	for range 2 {
		_, err := d.Read(1, 0)
		if err == nil || !strings.Contains(err.Error(), "worker transport failed") {
			t.Fatal("did not fail closed", err)
		}
	}
}

// A whole read of a record goes to the worker as one request carrying its
// windows after the header, and reaches the worker's capture: the fake has no
// SRAM, so its status read fails there and the error comes back. A request
// whose parameters are not whole windows is refused; without a worker, or
// beyond a packet, the read is the caller's to make.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-033
func TestWorkerRecallRequest(t *testing.T) {
	d, _ := workerFixture(t)
	dst := make([]byte, 64)
	owned, err := d.RecallIsolated(7, 0x12345, []uint32{10, 4, 8, 500, 0, 8}, dst)
	if !owned || err == nil || !strings.Contains(err.Error(), "unexpected fake read 1") {
		t.Fatalf("owned %v, error %v: want the worker's capture to have read the status", owned, err)
	}
	if owned, _ := d.RecallIsolated(7, 1, []uint32{0, 0, 1}, make([]byte, workerPayload+4)); owned {
		t.Fatal("a read beyond a worker packet was sent")
	}
	if owned, _ := d.RecallIsolated(7, 1, make([]uint32, 3*(sramcapture.RecordReadsMax+1)), dst); owned {
		t.Fatal("more windows than a request carries were sent")
	}
	if owned, _ := (&Dev{fd: -1}).RecallIsolated(7, 1, []uint32{0, 0, 1}, dst); owned {
		t.Fatal("a read was sent without a worker")
	}
	w := &acquisitionWorker{bus: &workerFake{}}
	var request [workerHeader + 10]byte
	binary.LittleEndian.PutUint16(request[8:10], workerRecall)
	binary.LittleEndian.PutUint32(request[16:20], 16)
	w.handle(request[:])
	if w.response[10] != 1 || !strings.Contains(string(w.response[workerHeader:]), "invalid recall request") {
		t.Fatal("a recall request without whole windows was served")
	}
}

// ReadMany through a worker reads the registers in order in one round trip,
// reports a failed read, refuses the worker's decoded port, and without a
// worker reads them one by one.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-129
func TestWorkerReadMany(t *testing.T) {
	d, f := workerFixture(t)
	got := make([]uint16, 4)
	if err := d.ReadMany(1, []uint16{13, 61, 73, 14}, got); err != nil {
		t.Fatal(err)
	}
	if want := []uint16{10, 7, 0x5201, sramcapture.QualifiedMapID}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if err := d.ReadMany(3, []uint16{1, 2}, got); err != nil || got[0] != 1^0x55 || got[1] != 2^0x55 {
		t.Fatalf("CS3 reads %v, %v", got[:2], err)
	}
	if err := d.ReadMany(1, []uint16{13, 1}, got); err == nil || !strings.Contains(err.Error(), "unexpected fake read 1") {
		t.Fatalf("a failed read: %v", err)
	}
	if err := d.ReadMany(1, []uint16{13, 200}, got); err == nil {
		t.Fatal("a selector past the schema was read")
	}
	f.active.Store(0)
	w := &acquisitionWorker{bus: f, active: true}
	var request [workerHeader + 4]byte
	binary.LittleEndian.PutUint16(request[8:10], workerReadMany)
	request[10] = 1
	binary.LittleEndian.PutUint32(request[16:20], 4)
	binary.LittleEndian.PutUint16(request[workerHeader:], 13)
	binary.LittleEndian.PutUint16(request[workerHeader+2:], 59)
	w.handle(request[:])
	if w.response[10] != 1 {
		t.Fatal("the worker's decoded event port was read for the parent")
	}
	if err := (&Dev{fd: -1}).ReadMany(1, []uint16{13, 14}, got); err == nil {
		t.Fatal("without a worker or a device, a read succeeded")
	}
	if err := d.ReadMany(1, []uint16{13, 14}, got[:1]); err == nil {
		t.Fatal("a read into a short buffer succeeded")
	}
}

// RawWriteMany through a worker makes every write in order, in batches past
// a packet's room, and refuses the worker's FIFO control.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-129
func TestWorkerRawWriteMany(t *testing.T) {
	d, f := workerFixture(t)
	regs := make([][2]uint16, 30)
	for i := range regs {
		regs[i] = [2]uint16{uint16(80 + i%10), uint16(i)}
	}
	before := f.writes.Load()
	if err := d.RawWriteMany(regs); err != nil {
		t.Fatal(err)
	}
	if got := f.writes.Load() - before; got != 30 {
		t.Fatalf("%d writes, want 30", got)
	}
	if err := d.RawWriteMany([][2]uint16{{57, 1}, {80, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := d.RawWriteMany([][2]uint16{{81, 1}, {60, 1}}); err == nil {
		t.Fatal("the worker's FIFO control was written for the parent")
	}
	if err := d.RawWriteMany([][2]uint16{{81, 1}, {200, 1}}); err == nil {
		t.Fatal("a selector past the schema was written")
	}
}

// lateConn is the worker's connection as this program finds it after it was
// held for seconds: the deadline has passed, and the reply lies there.
type lateConn struct {
	net.Conn
	held   int // how many looks still find the deadline passed
	writes int
}

// TRLC-LINKS: REQ-SDS-013
func (c *lateConn) Write(b []byte) (int, error) { c.writes++; return c.Conn.Write(b) }

// TRLC-LINKS: REQ-SDS-013
func (c *lateConn) Read(b []byte) (int, error) {
	if c.held > 0 {
		c.held--
		return 0, os.ErrDeadlineExceeded
	}
	return c.Conn.Read(b)
}

// A program held past a call's deadline takes the reply that lies there, and
// asks once: the worker is not lost. One that never answers is, and the
// application hears it.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func TestWorkerReplyAfterTheDeadlineIsTaken(t *testing.T) {
	d, _ := workerFixture(t)
	d.remote.lost = make(chan error, 1)
	late := &lateConn{Conn: d.remote.conn, held: workerTurns}
	d.remote.conn = late
	if v, err := d.Read(1, 61); err != nil || v != 7 || late.writes != 1 {
		t.Fatalf("read %d, %v, after %d requests", v, err, late.writes)
	}
	if v, err := d.Read(1, 61); err != nil || v != 7 {
		t.Fatalf("the next read: %d, %v", v, err)
	}
	select {
	case err := <-d.WorkerLost():
		t.Fatal("told lost:", err)
	default:
	}
	late.held = 1 << 30
	if _, err := d.Read(1, 61); err == nil {
		t.Fatal("a worker that never answers did not fail the call")
	}
	if err := <-d.WorkerLost(); err == nil {
		t.Fatal("lost without a reason")
	}
}

// A reply that comes seconds after the socket's own deadline is taken: each look
// after it has a deadline ahead of it.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func TestWorkerReplyLaterThanTheSocketsDeadline(t *testing.T) {
	d, f := workerFixture(t)
	f.slow.Store(int64(workerFirst + time.Second))
	from := time.Now()
	if v, err := d.Read(1, 61); err != nil || v != 7 || time.Since(from) < workerFirst {
		t.Fatalf("read %d, %v, after %v", v, err, time.Since(from))
	}
}

// TestMain is the tests, or the worker process one of them starts.
// TRLC-LINKS: REQ-SDS-001
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "--acquisition-worker" {
		f := &workerFake{}
		capture, err := sramcapture.New(f)
		if err != nil {
			os.Exit(1)
		}
		w := &acquisitionWorker{bus: f, capture: capture, ring: make([]byte, workerQueueEvents*32), logf: func(string, ...any) {}}
		if w.mapReplyArea(); w.reply == nil {
			os.Exit(1)
		}
		_ = w.serve(4)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Two processes share the reply area: large replies of a worker started as the
// application starts it are whole, one after the other, and it ends when asked.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func TestAWorkerProcessRepliesThroughTheSharedArea(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	d := &Dev{fd: int(null.Fd())}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.StartWorker(self, t.Logf); err != nil {
		t.Fatal(err)
	}
	conn := &packetConn{Conn: d.remote.conn}
	d.remote.conn = conn
	for _, n := range []int{65024, 512, 4096, 65024} {
		got := make([]byte, n)
		if err := d.PopBytesChecked(25, got); err != nil {
			t.Fatal(err)
		}
		for i, v := range got {
			if v != byte(i+17) {
				t.Fatalf("byte %d of %d is %d", i, n, v)
			}
		}
	}
	if conn.most > 4096 {
		t.Errorf("a packet of %d bytes", conn.most)
	}
	if err := d.CloseWorker(); err != nil {
		t.Errorf("asked to end: %v", err)
	}
}

// packetConn notes the largest packet that comes from the worker.
type packetConn struct {
	net.Conn
	most int
}

// TRLC-LINKS: REQ-SDS-013
func (c *packetConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.most = max(c.most, n)
	return n, err
}

// No reply makes the kernel look for a large piece of memory in a row: the
// largest goes through the shared memory, whole and right, and the next small one
// through the socket again.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func TestWorkerLargeRepliesTakeNoLargePacket(t *testing.T) {
	d, _ := workerFixture(t)
	conn := &packetConn{Conn: d.remote.conn}
	d.remote.conn = conn
	got := make([]byte, 65024)
	if err := d.PopBytesChecked(25, got); err != nil {
		t.Fatal(err)
	}
	for i, v := range got {
		if v != byte(i+17) {
			t.Fatalf("byte %d is %d", i, v)
		}
	}
	if conn.most > 4096 {
		t.Errorf("a packet of %d bytes", conn.most)
	}
	if v, err := d.Read(1, 61); err != nil || v != 7 {
		t.Errorf("then a register: %d, %v", v, err)
	}
}

// A read that took long is logged with where its time went; a short one is not.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-033
func TestWorkerTellsOfASlowRead(t *testing.T) {
	var said []string
	logf := func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }
	var s slowRead
	s.begin(workerRecall)
	s.handled()
	s.end(logf)
	s.begin(workerRead)
	s.end(logf)
	if len(said) != 0 {
		t.Fatalf("logged %q", said)
	}
	s.begin(workerRecall)
	s.asked = s.asked.Add(-3 * time.Second)
	s.handled()
	s.refused = 12
	s.end(logf)
	if len(said) != 1 || !strings.Contains(said[0], "refused 12 times") {
		t.Fatalf("logged %q", said)
	}
}

// The reply area lies behind the stream ring in the file both processes map.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-035
func TestTheReplyAreaIsBehindTheRing(t *testing.T) {
	f, err := createSharedRing()
	if err != nil {
		t.Skip("no RAM file system here:", err)
	}
	defer func() { _ = f.Close() }()
	app, err := mapSharedRing(f)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Munmap(app) }()
	area, err := mapReply(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Munmap(area) }()
	area[0], area[workerPayload-1] = 3, 4
	if len(app) != workerSharedBytes || app[workerStreamBytes-1] != 0 || app[workerStreamBytes] != 3 || app[len(app)-1] != 4 {
		t.Error("the app does not see the worker's reply where it looks")
	}
}

// A worker that answers is given up for good, once, when the FPGA behind it
// cannot be brought back; without a worker nobody hears it.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func TestLoseGivesUpAWorkerThatAnswers(t *testing.T) {
	(&Dev{}).Lose(errors.New("no worker"))
	d := &Dev{remote: &workerClient{lost: make(chan error, 1)}}
	stuck := errors.New("stuck")
	d.Lose(stuck)
	d.Lose(errors.New("again"))
	if err := <-d.WorkerLost(); !errors.Is(err, stuck) {
		t.Fatal(err)
	}
}

// A worker whose end leaves no state to tell of is told as lost all the same.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func TestAWorkersEndIsToldWithoutItsState(t *testing.T) {
	c := &workerClient{done: make(chan error, 1), lost: make(chan error, 1), logf: t.Logf}
	c.ended(1, nil, errors.New("no child process"))
	if len(c.done) != 1 || len(c.lost) != 1 {
		t.Errorf("told %d and %d times, want once each", len(c.done), len(c.lost))
	}
}
