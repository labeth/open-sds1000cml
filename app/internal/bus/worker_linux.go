// ENGMODEL-OWNER-UNIT: FU-APP-BUS

package bus

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/labeth/open-dso-core/faults"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

const (
	workerMagic  = 0x57435141
	workerHeader = 24
)

// workerPayload bounds one worker packet: 2048 decoded events. At 512 a call
// the parent's pulls cap a decoded stream near 82 k events/s and the
// worker's ring overflows (continuous 921600 Bd UART).
const workerPayload = 65536

const (
	workerHello uint16 = iota
	workerRead
	workerWrite
	workerPop
	workerEvents
	workerLineMode // value: serial protocol id, 0 = off (ADR-STREAM-LINES-IN-WORKER)
	workerLines    // selector:value = first absolute line, plane bit 0 = flush
	// ADR-STREAM-IMAGE: the worker drains the stream banks itself.
	workerStreamPump  // value 1 = start draining from ordinal 0, 0 = stop, streamPumpHold = take the ring's memory
	workerStreamWords // payload: 8-byte ordinal of the first word, then words
	// workerRecall: whole reads of the frozen record the request names
	// (sramcapture.Capture.RecallRecord); the request carries its parameters
	// after its header, the record's epoch in the header's.
	workerRecall
	// workerPanel: the front panel's scan frame and counters
	// (sramcapture.Capture.ReadPanel) in one round trip, not 22.
	workerPanel
	// workerReadMany: the registers whose selectors follow the header, 16
	// bits each, of one plane, read in order in one round trip.
	workerReadMany
	// workerWriteMany: CS1 writes, a selector and a value of 16 bits each
	// after the header, made in order in one round trip.
	workerWriteMany
	// workerStreamPeek: the epoch field gives back that many stream bytes
	// the app read in place; the reply says where the ready words are in
	// the shared ring (stream_ring_linux.go).
	workerStreamPeek
	// workerRecallShared: workerRecall's reads, written to the shared ring
	// (its first selector<<16|value bytes) instead of the reply, which
	// gives back the bytes written: a record larger than a packet in one
	// round trip, at the bus's rate. Refused while a stream is pumping.
	workerRecallShared
	// workerStackDownload: the first value moments of the stacking tile
	// (sramcapture.Capture.StackDownloadWords) in one round trip.
	workerStackDownload
)

// workerRecallParams bounds a workerRecall request's parameters: the
// record's id, then per read (at most sramcapture.RecordReadsMax) the
// window's first word, the bucket's words (0: raw) and the bucket or word
// count, each 32 bits little-endian.
const workerRecallParams = 4 + 12*sramcapture.RecordReadsMax

type workerClient struct {
	mu       sync.Mutex
	conn     net.Conn
	cmd      *exec.Cmd
	done     chan error
	sequence uint32
	deadline time.Time // the socket's deadline as last set (callSplit)
	// request is callSplit's packet, kept (under mu): a socket write takes
	// it to the heap, a fresh one a register access.
	request   [workerHeader + workerRecallParams]byte
	failed    error
	lost      chan error  // the error that ended the worker's service, once
	gone      atomic.Bool // lost has it
	closing   atomic.Bool // CloseWorker ends it: that is no loss
	watch     *workerWatch
	logf      func(string, ...any)
	fast      bool
	closeOnce sync.Once
	closeErr  error
	response  [workerHeader + workerPayload]byte
	shared    []byte // the stream ring, read-only, when the worker has it
	reply     []byte // the reply area behind it (workerInline)
}

// StartWorker transfers GPMC ownership before the engine starts. Dup refers to
// the original inherited open file; neither process opens /dev/Gpmc again.
// The parent never uses its DMA mapping after the worker's ready handshake.
// StartWorker and CloseWorker run on the startup goroutine. Keeping its thread
// locked makes Linux's parent-thread death signal follow the worker's lifetime.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-002, REQ-SDS-013
func (d *Dev) StartWorker(executable string, logf func(string, ...any)) error {
	if d.remote != nil {
		return errors.New("bus: worker already owns GPMC")
	}
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	parent := os.NewFile(uintptr(pair[0]), "worker-parent")
	child := os.NewFile(uintptr(pair[1]), "worker-child")
	defer func() { _ = parent.Close() }()
	defer func() { _ = child.Close() }()
	fd, err := syscall.Dup(d.fd)
	if err != nil {
		return err
	}
	inherited := os.NewFile(uintptr(fd), "inherited-gpmc-duplicate")
	defer func() { _ = inherited.Close() }()
	conn, err := net.FileConn(parent)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(context.Background(), executable, "--acquisition-worker")
	cmd.ExtraFiles = []*os.File{inherited, child}
	var shared []byte
	if ring, err := createSharedRing(); err != nil {
		logf("bus: no shared stream ring (%v); stream words go through the socket", err)
	} else {
		defer func() { _ = ring.Close() }()
		if shared, err = mapSharedRing(ring); err != nil {
			logf("bus: shared stream ring map: %v; stream words go through the socket", err)
			shared = nil
		} else {
			cmd.ExtraFiles = append(cmd.ExtraFiles, ring)
		}
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	runtime.LockOSThread()
	if err = cmd.Start(); err != nil {
		runtime.UnlockOSThread()
		_ = conn.Close()
		return err
	}
	c := &workerClient{conn: conn, cmd: cmd, done: make(chan error, 1), lost: make(chan error, 1), logf: logf}
	if shared != nil {
		c.shared, c.reply = shared[:workerStreamBytes:workerStreamBytes], shared[workerStreamBytes:]
	}
	c.watch = &workerWatch{worker: cmd.Process.Pid, thread: syscall.Gettid()}
	ended := make(chan struct{})
	keep := faults.Keeper{Logf: logf}
	keep.Go("the watch on the worker", func() { c.watch.run(ended) })
	keep.Go("the wait for the worker", func() {
		err := cmd.Wait()
		close(ended)
		c.ended(cmd.Process.Pid, cmd.ProcessState, err)
	})
	var ready [1]byte
	n, err := c.call(workerHello, 0, 0, 0, 0, ready[:])
	if err != nil || n != 1 {
		_ = conn.Close()
		_ = cmd.Process.Kill()
		<-c.done //nolint:errcheck // the worker was killed: its exit status is not news
		runtime.UnlockOSThread()
		return fmt.Errorf("bus: worker startup failed: %w", err)
	}
	c.fast = ready[0] != 0
	if d.edma != nil && !c.fast {
		_ = conn.Close()
		_ = cmd.Process.Kill()
		<-c.done //nolint:errcheck // the worker was killed: its exit status is not news
		runtime.UnlockOSThread()
		return errors.New("bus: worker lost qualified DMA capability")
	}
	d.remote = c
	if d.edma != nil {
		d.edma.closeFn()
		d.edma = nil
	}
	logf("bus: acquisition worker pid=%d owns inherited GPMC; fast drain=%v", cmd.Process.Pid, c.fast)
	return nil
}

// CloseWorker must follow engine shutdown. Closing the socket wakes the child;
// no fallback to parent hardware access is permitted, even after a failure.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-002, REQ-SDS-013
func (d *Dev) CloseWorker() error {
	if d.remote == nil {
		return nil
	}
	c := d.remote
	c.closeOnce.Do(func() {
		c.closing.Store(true)
		_ = c.conn.Close()
		if c.gone.Load() { // it hangs, or is gone: it is not waited for
			_ = c.cmd.Process.Kill()
		}
		select {
		case c.closeErr = <-c.done:
		case <-time.After(3 * time.Second):
			_ = c.cmd.Process.Kill()
			select {
			case c.closeErr = <-c.done:
			case <-time.After(time.Second): // held in a driver: the agent ends what is left
				c.closeErr = errors.New("bus: the worker does not end")
			}
		}
		runtime.UnlockOSThread()
	})
	return c.closeErr
}

// call never retries a request with uncertain consumption. A protocol or socket
// failure permanently invalidates this proxy; reported device errors do not.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (c *workerClient) call(op uint16, plane uint8, selector, value uint16, epoch uint32, dst []byte) (int, error) {
	return c.callWith(op, plane, selector, value, epoch, nil, dst)
}

// callWith is call with params sent after the request's header.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (c *workerClient) callWith(op uint16, plane uint8, selector, value uint16, epoch uint32, params, dst []byte) (int, error) {
	return c.callSplit(op, plane, selector, value, epoch, params, nil, dst)
}

// callSplit is callWith with the reply's first len(head) bytes copied to
// head and the rest to dst: a stream reply's ordinal goes apart from its
// words, which land where the caller keeps them.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013, REQ-SDS-035
func (c *workerClient) callSplit(op uint16, plane uint8, selector, value uint16, epoch uint32, params, head, dst []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed != nil {
		return 0, c.failed
	}
	want := len(head) + len(dst)
	if want > workerPayload {
		return 0, errors.New("bus: oversized worker response")
	}
	c.sequence++
	if len(params) > workerRecallParams {
		return 0, errors.New("bus: oversized worker request")
	}
	request := c.request[:workerHeader+copy(c.request[workerHeader:], params)]
	binary.LittleEndian.PutUint32(request[:4], workerMagic)
	binary.LittleEndian.PutUint32(request[4:8], c.sequence)
	binary.LittleEndian.PutUint16(request[8:10], op)
	request[10], request[11] = plane, 1
	binary.LittleEndian.PutUint16(request[12:14], selector)
	binary.LittleEndian.PutUint16(request[14:16], value)
	binary.LittleEndian.PutUint32(request[16:20], uint32(want))
	binary.LittleEndian.PutUint32(request[20:24], epoch)
	n, err := c.exchange(request)
	if err == nil && (n < workerHeader || binary.LittleEndian.Uint32(c.response[:4]) != workerMagic || binary.LittleEndian.Uint32(c.response[4:8]) != c.sequence || binary.LittleEndian.Uint16(c.response[8:10]) != op) {
		err = errors.New("invalid worker response")
	}
	var data []byte
	if err == nil {
		var ok bool
		if data, ok = c.payload(n); !ok {
			err = errors.New("invalid worker response")
		}
	}
	if err != nil {
		return 0, c.fail(fmt.Errorf("bus: worker transport failed (consumption uncertain): %w", err))
	}
	if c.response[10] != 0 {
		return 0, fmt.Errorf("bus worker: %s", data)
	}
	if len(data) > want {
		return 0, c.fail(errors.New("bus: oversized worker payload"))
	}
	k := copy(head, data)
	return k + copy(dst, data[k:]), nil
}

// A call's wait: workerTurn for each of workerTurns looks at the socket, and up
// to workerFirst for the first. The deadline is a time of day, and a computer
// short of memory holds this program for seconds: when it runs again the
// deadline has passed and the reply lies there. A look after that takes it; a
// worker that hangs still fails a call after some 6 s.
const (
	workerFirst = 3 * time.Second
	workerTurn  = 2 * time.Second
	workerTurns = 2
)

// exchange sends request, once, and waits for its reply in c.response.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (c *workerClient) exchange(request []byte) (n int, err error) {
	// The deadline is moved on only once less than 2 s of it is left: a call
	// does not pay for re-arming the poller's timer every time. The age is read
	// on the monotonic clock alone: time.Now is two system calls on the
	// device's kernel (no vDSO), time.Since one.
	if c.deadline.IsZero() || time.Since(c.deadline) > -2*time.Second {
		c.within(workerFirst)
	}
	late := 0
	for sent := false; ; {
		if !sent {
			// a packet goes whole or not at all: one that met the deadline was not sent
			if n, err = c.conn.Write(request); err == nil && n != len(request) {
				return 0, errors.New("short worker request")
			}
			sent = err == nil
		}
		if sent {
			n, err = c.conn.Read(c.response[:])
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) || late == workerTurns {
			break
		}
		late++
		c.within(workerTurn)
	}
	if late > 0 && err == nil && c.logf != nil {
		c.logf("bus: the worker's reply came after its deadline (look %d)", late+1)
	}
	return n, err
}

// within sets the socket's deadline.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (c *workerClient) within(d time.Duration) {
	c.deadline = time.Now().Add(d)
	_ = c.conn.SetDeadline(c.deadline)
}

// fail ends the worker's service for err, for good. c.mu is held.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (c *workerClient) fail(err error) error {
	c.failed = err
	_ = c.conn.Close()
	c.lose(err)
	return err
}

// ended tells who waits that worker pid ended in state, nil when that could not
// be had, and of err; the log hears of it last, so nothing there keeps it from them.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (c *workerClient) ended(pid int, state *os.ProcessState, err error) {
	closing := c.closing.Load()
	c.done <- err
	c.lose(fmt.Errorf("bus: the worker ended: %v", err)) //nolint:errorlint // nil too: it ended by itself
	if state == nil || closing {
		return
	}
	if u, ok := state.SysUsage().(*syscall.Rusage); ok {
		c.logf("bus: acquisition worker %d ended: %v; its VmRSS was %d kB at the most", pid, state, u.Maxrss)
	}
}

// lose tells the application, once, that the worker serves no more.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (c *workerClient) lose(err error) {
	if c.lost != nil && c.gone.CompareAndSwap(false, true) {
		if c.watch != nil && !c.closing.Load() {
			c.logf("%s", c.watch.tell(err))
		}
		c.lost <- err
	}
}

// WorkerLost gives the error once the worker serves no more: it ended, or left
// a call without a reply. What the FPGA was doing is then not known, and only a
// new process brings it up again. nil without a worker.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (d *Dev) WorkerLost() <-chan error {
	if d.remote == nil {
		return nil
	}
	return d.remote.lost
}

// Lose has WorkerLost give err, once, though the worker still answers: the FPGA
// behind it cannot be brought back.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (d *Dev) Lose(err error) {
	if d.remote != nil {
		d.remote.lose(err)
	}
}

// RecallIsolated has the worker make reads of the frozen record (epoch,
// record) names, windows holding each one's first word, bucket words (0: raw)
// and bucket or word count, into dst whole (sramcapture.Capture.RecallRecord):
// one round trip for them all. owned is false without a worker, or when they
// exceed a worker packet.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-033
func (d *Dev) RecallIsolated(epoch, record uint32, windows []uint32, dst []byte) (bool, error) {
	if d.remote == nil || len(dst) == 0 || len(windows) == 0 || len(windows)%3 != 0 || 4+4*len(windows) > workerRecallParams {
		return false, nil
	}
	if len(dst) > workerPayload {
		return d.recallShared(epoch, record, windows, dst)
	}
	var params [workerRecallParams]byte
	binary.LittleEndian.PutUint32(params[:], record)
	for i, v := range windows {
		binary.LittleEndian.PutUint32(params[4+4*i:], v)
	}
	n, err := d.remote.callWith(workerRecall, 0, 0, 0, epoch, params[:4+4*len(windows)], dst)
	if err == nil && n != len(dst) {
		err = fmt.Errorf("bus: short worker recall: %d of %d bytes", n, len(dst))
	}
	return true, err
}

// recallShared has the worker make reads larger than a packet into the
// shared ring and copies them out: one round trip, not one a burst (the
// app's own recall through the worker read a record at 1.75 MB/s). owned
// is false without the shared ring or with reads larger than it.
// TRLC-LINKS: REQ-SDS-033, REQ-SDS-013
func (d *Dev) recallShared(epoch, record uint32, windows []uint32, dst []byte) (bool, error) {
	if d.remote.shared == nil || len(dst) > len(d.remote.shared) {
		return false, nil
	}
	if len(dst) > keepRing {
		return d.recallParts(epoch, record, windows, dst)
	}
	var params [workerRecallParams]byte
	binary.LittleEndian.PutUint32(params[:], record)
	for i, v := range windows {
		binary.LittleEndian.PutUint32(params[4+4*i:], v)
	}
	var got [4]byte
	size := uint32(len(dst)) //nolint:gosec // G115: a recall destination is at most a record (32 MB)
	n, err := d.remote.callWith(workerRecallShared, 0, uint16(size>>16), uint16(size&0xffff), epoch, params[:4+4*len(windows)], got[:])
	if err != nil {
		return true, err
	}
	if n != len(got) {
		return true, errors.New("bus: short shared recall reply")
	}
	switch binary.LittleEndian.Uint32(got[:]) {
	case 0:
		return false, nil // the ring is the stream's now
	case size:
	default:
		return true, errors.New("bus: short shared recall")
	}
	copy(dst, d.remote.shared[:len(dst)])
	return true, nil
}

// recallParts makes reads larger than the part of the ring that is always there,
// a part of them at a time; each checks that the record is the same one.
// TRLC-LINKS: REQ-SDS-033, REQ-SDS-013
func (d *Dev) recallParts(epoch, record uint32, windows []uint32, dst []byte) (bool, error) {
	raw, buckets := 0, 0
	for i := 0; i < len(windows); i += 3 {
		if windows[i+1] == 0 {
			raw += int(windows[i+2])
		} else {
			buckets += int(windows[i+2])
		}
	}
	pairs := 0 // bytes a bucket
	if buckets > 0 {
		pairs = (len(dst) - 4*raw) / buckets
	}
	if buckets > 0 && pairs <= 0 || 4*raw+pairs*buckets != len(dst) {
		return false, nil // not reads of whole words and buckets
	}
	for i := 0; i < len(windows); i += 3 {
		at, bucket, count, size, step := windows[i], windows[i+1], int(windows[i+2]), pairs, windows[i+1]
		if bucket == 0 {
			size, step = 4, 1
		}
		for count > 0 {
			n := min(count, keepRing/size)
			owned, err := d.RecallIsolated(epoch, record, []uint32{at, bucket, uint32(n)}, dst[:n*size]) //nolint:gosec // G115: a part of a count of 32 bits
			if !owned || err != nil {
				return owned, err
			}
			dst, count = dst[n*size:], count-n
			at += uint32(n) * step //nolint:gosec // G115: inside the record
		}
	}
	return true, nil
}

// StackDownloadIsolated has the worker read the tile's first n moments
// (sramcapture.Capture.StackDownloadWords) into dst; owned is false without
// a worker.
// TRLC-LINKS: REQ-SDS-141, REQ-SDS-013
func (d *Dev) StackDownloadIsolated(n int, dst []byte) (bool, error) {
	if d.remote == nil || n <= 0 || n > 0xffff || len(dst) > workerPayload {
		return false, nil
	}
	got, err := d.remote.call(workerStackDownload, 0, 0, uint16(n), 0, dst)
	if err == nil && got != len(dst) {
		err = errors.New("bus: short worker stack download")
	}
	return true, err
}

// ReadIsolatedPanel has the worker read the front panel's scan frame and
// counters (sramcapture.Capture.ReadPanel's eleven words, in its order);
// owned is false without a worker. The panel is read 25 times a second.
// TRLC-LINKS: REQ-SDS-022, REQ-SDS-013
func (d *Dev) ReadIsolatedPanel() (words [11]uint16, owned bool, err error) {
	if d.remote == nil {
		return words, false, nil
	}
	var buf [22]byte
	n, err := d.remote.call(workerPanel, 0, 0, 0, 0, buf[:])
	if err == nil && n != len(buf) {
		err = errors.New("bus: short worker panel read")
	}
	if err != nil {
		return words, true, err
	}
	for i := range words {
		words[i] = binary.LittleEndian.Uint16(buf[2*i:])
	}
	return words, true, nil
}

// ReadIsolatedDecodedBytes bypasses hardware FIFO reads only when this Dev is a
// proxy. The worker returns complete versioned event records from its own ring.
// TRLC-LINKS: REQ-SDS-013
func (d *Dev) ReadIsolatedDecodedBytes(epoch uint32, dst []byte) (int, bool, error) {
	if d.remote == nil {
		return 0, false, nil
	}
	n, err := d.remote.call(workerEvents, 0, 0, 0, epoch, dst)
	return n, true, err
}

// streamPumpHold is workerStreamPump's value that takes the ring's memory.
const streamPumpHold = 2

// HoldIsolatedStreamRing has the worker take the stream ring's memory, before the
// stream starts; an error when the scope has not that much. The pump that stops
// (SetIsolatedStreamPump) gives it back.
// TRLC-LINKS: REQ-SDS-035
func (d *Dev) HoldIsolatedStreamRing() error {
	if d.remote == nil {
		return nil
	}
	_, err := d.remote.call(workerStreamPump, 0, 0, streamPumpHold, 0, nil)
	return err
}

// SetIsolatedStreamPump makes the worker drain the stream banks (on) into its
// ring, at its FIFO service, from ordinal 0; owned is false without a worker.
// TRLC-LINKS: REQ-SDS-035
func (d *Dev) SetIsolatedStreamPump(on bool) (bool, error) {
	if d.remote == nil {
		return false, nil
	}
	v := uint16(0)
	if on {
		v = 1
	}
	_, err := d.remote.call(workerStreamPump, 0, 0, v, 0, nil)
	return true, err
}

// ReadIsolatedStream takes drained stream words from the worker's ring into
// dst (whole 32-bit words) and returns the ordinal of the first. A fault or
// ring overflow is an error: the stream lost words.
// TRLC-LINKS: REQ-SDS-035
func (d *Dev) ReadIsolatedStream(dst []byte) (first uint64, n int, owned bool, err error) {
	if d.remote == nil {
		return 0, 0, false, nil
	}
	var head [8]byte
	limit := min(len(dst), workerPayload-8) &^ 3
	m, err := d.remote.callSplit(workerStreamWords, 0, 0, 0, 0, nil, head[:], dst[:limit])
	if err != nil || m < 8 {
		if err == nil {
			err = errors.New("bus: short worker stream reply")
		}
		return 0, 0, true, err
	}
	return binary.LittleEndian.Uint64(head[:]), m - 8, true, nil
}

// RawWriteMany makes the CS1 writes regs (selector, value) in order, as
// RawWrite each: with a bus worker a round trip for up to thirteen, not one
// each (a decoder's trigger setup writes up to nine).
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-129
func (d *Dev) RawWriteMany(regs [][2]uint16) error {
	if d.remote == nil || len(regs) < 2 {
		for _, r := range regs {
			if err := d.RawWrite(r[0], r[1]); err != nil {
				return err
			}
		}
		return nil
	}
	const per = workerRecallParams / 4
	for len(regs) > 0 {
		n := min(len(regs), per)
		var params [workerRecallParams]byte
		for i, r := range regs[:n] {
			binary.LittleEndian.PutUint16(params[4*i:], r[0])
			binary.LittleEndian.PutUint16(params[4*i+2:], r[1])
		}
		if _, err := d.remote.callWith(workerWriteMany, PlaneCS1, 0, 0, 0, params[:4*n], nil); err != nil {
			return fmt.Errorf("bus: write cs1: %w", err)
		}
		regs = regs[n:]
	}
	return nil
}

// ReadMany reads the registers sels of plane into dst in order: with a bus
// worker in one round trip, not one each (a capture's status reads twenty).
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-129
func (d *Dev) ReadMany(plane uint8, sels, dst []uint16) error {
	if len(dst) < len(sels) {
		return fmt.Errorf("bus: read of %d registers into %d", len(sels), len(dst))
	}
	if d.remote == nil || len(sels) < 2 || 2*len(sels) > workerRecallParams || !validPlane(plane) {
		for i, sel := range sels {
			v, err := d.Read(plane, sel)
			if err != nil {
				return err
			}
			dst[i] = v
		}
		return nil
	}
	var params [workerRecallParams]byte
	for i, sel := range sels {
		binary.LittleEndian.PutUint16(params[2*i:], sel)
	}
	var out [workerRecallParams]byte
	n, err := d.remote.callWith(workerReadMany, plane, 0, 0, 0, params[:2*len(sels)], out[:2*len(sels)])
	if err != nil {
		return fmt.Errorf("bus: read cs%d: %w", plane, err)
	}
	if n != 2*len(sels) {
		return errors.New("bus: short worker register reads")
	}
	for i := range sels {
		dst[i] = binary.LittleEndian.Uint16(out[2*i:])
	}
	return nil
}

// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (d *Dev) workerIOCTL(req uintptr, b *[6]byte) error {
	sel := binary.LittleEndian.Uint16(b[2:4])
	if req == reqRead {
		n, err := d.remote.call(workerRead, b[0], sel, 0, 0, b[4:6])
		if err == nil && n != 2 {
			return errors.New("bus: short worker register read")
		}
		return err
	}
	_, err := d.remote.call(workerWrite, b[0], sel, binary.LittleEndian.Uint16(b[4:6]), 0, nil)
	runtime.KeepAlive(b)
	return err
}

// SetIsolatedLineMode makes the worker build the decoded-stream transcript
// for a serial protocol (0 stops it); owned is false without a worker.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func (d *Dev) SetIsolatedLineMode(proto int) (bool, error) {
	if d.remote == nil {
		return false, nil
	}
	_, err := d.remote.call(workerLineMode, 0, 0, uint16(proto&0xffff), 0, nil)
	return true, err
}

// ReadIsolatedLines fetches encoded transcript lines from absolute index from
// (decodedlines wire format); flush completes the line in progress first.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func (d *Dev) ReadIsolatedLines(epoch uint32, from int, flush bool, dst []byte) (int, bool, error) {
	if d.remote == nil {
		return 0, false, nil
	}
	plane := uint8(0)
	if flush {
		plane = 1
	}
	n, err := d.remote.call(workerLines, plane, uint16((from>>16)&0xffff), uint16(from&0xffff), epoch, dst)
	return n, true, err
}
