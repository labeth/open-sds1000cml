// ENGMODEL-OWNER-UNIT: FU-APP-BUS

package bus

import (
	"encoding/binary"
	"syscall"
	"time"
)

// A reply's payload of more than workerInline bytes goes through the shared
// memory's reply area, behind the stream ring, and the socket carries its header
// alone. The device's kernel keeps a socket's packet in one piece of memory in a
// row: 128 KB for a reply of 64 KB. A scope that has run for a while has no such
// piece; the kernel then throws out other programs' pages to make one, or
// refuses the packet, over and over, for seconds.
const workerInline = 2048

// The header's byte 11 says where the payload is.
const (
	payloadInline = 1
	payloadShared = 2
)

// workerSharedBytes is the file the app and its worker share: the stream ring,
// then the reply area.
const workerSharedBytes = workerStreamBytes + workerPayload

// mapReplyArea maps the reply area in the worker.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (w *acquisitionWorker) mapReplyArea() {
	if !workerHasSharedRing() {
		return
	}
	area, err := mapReply(sharedRingFD)
	if err != nil {
		w.logf("acquisition worker: the shared reply area: %v; replies go through the socket", err)
		return
	}
	w.reply = area
}

// mapReply maps the reply area of the shared file fd to write, its memory taken at
// once: a first write that finds the RAM file system full would end the process.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func mapReply(fd int) ([]byte, error) {
	area, err := syscall.Mmap(fd, workerStreamBytes, workerPayload, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	if err := syscall.Mlock(area); err != nil {
		_ = syscall.Munmap(area)
		return nil, err
	}
	return area, nil
}

// place puts the payload of the reply at hand, n bytes with its header, into the
// reply area when it is a large one, and is the bytes the socket then carries.
// One request is served at a time: the app has taken the last payload.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (w *acquisitionWorker) place(n int) int {
	w.response[11] = payloadInline
	if w.reply == nil || n-workerHeader <= workerInline {
		return n
	}
	copy(w.reply, w.response[workerHeader:n])
	w.response[11] = payloadShared
	return workerHeader
}

// payload is the payload of the reply of n bytes in c.response; false when the
// header and what came do not agree.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-013
func (c *workerClient) payload(n int) ([]byte, bool) {
	size := binary.LittleEndian.Uint32(c.response[16:20])
	switch c.response[11] {
	case payloadInline:
		return c.response[workerHeader:n], uint64(size) == uint64(n-workerHeader) //nolint:gosec // G115: n is at least the header
	case payloadShared:
		if n != workerHeader || uint64(size) > uint64(len(c.reply)) {
			return nil, false
		}
		return c.reply[:size], true
	}
	return nil, false
}

// slowRead times the read of a record the worker serves: a device's stall there
// is seen from the app as silence only.
type slowRead struct {
	asked   time.Time // when its request came; zero: no read
	took    time.Duration
	from    syscall.Rusage
	refused int // how often the kernel did not take the reply
}

// slowReadMost is the time a read may take before the log tells of it.
const slowReadMost = time.Second

// rusageThread asks for the calling thread's own usage.
const rusageThread = 1

// begin starts the timing of a request op that reads a record.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-033
func (s *slowRead) begin(op uint16) {
	*s = slowRead{}
	if op != workerRecall && op != workerRecallShared {
		return
	}
	s.asked = time.Now()
	_ = syscall.Getrusage(rusageThread, &s.from)
}

// handled marks the end of its work with the FPGA.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-033
func (s *slowRead) handled() {
	if !s.asked.IsZero() {
		s.took = time.Since(s.asked)
	}
}

// end logs the read, its reply sent, when it was slow.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-033
func (s *slowRead) end(logf func(string, ...any)) {
	if s.asked.IsZero() {
		return
	}
	all := time.Since(s.asked)
	s.asked = time.Time{}
	if all < slowReadMost || logf == nil {
		return
	}
	var u syscall.Rusage
	_ = syscall.Getrusage(rusageThread, &u)
	logf("acquisition worker: a record's read took %v: %v with the FPGA, %v for the reply, which the kernel refused %d times; %v of processor time, %d pages from the disk, waited %d times, put off %d times",
		all.Round(time.Millisecond), s.took.Round(time.Millisecond), (all - s.took).Round(time.Millisecond), s.refused,
		time.Duration(u.Utime.Nano()+u.Stime.Nano()-s.from.Utime.Nano()-s.from.Stime.Nano()).Round(time.Millisecond),
		u.Majflt-s.from.Majflt, u.Nvcsw-s.from.Nvcsw, u.Nivcsw-s.from.Nivcsw)
}
