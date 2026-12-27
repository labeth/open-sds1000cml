// ENGMODEL-OWNER-UNIT: FU-OTA-AGENT

package board

// Takeover sequence tests (spec 01 §2.2 inherit-then-kill), off-device:
//
//   - the factory SCPI service is a REAL localhost VXI-11 instrument stub
//     (same wire protocol, mirroring internal/vxi11's own fake), reached
//     through the vxi11Dial seam because port 111 cannot be bound in tests;
//   - the idle-confirm reads go through a fake gpmcReader (the interface seam
//     over the inherited /dev/Gpmc descriptor);
//   - the factory app is a REAL orphan process holding the fake Gpmc node, so
//     factoryCandidates (/proc discovery) and killFactory (SIGKILL) run for
//     real;
//   - the watchdog device is a plain temp file (open+write succeed, so
//     Acquire arms immediately).
//
// Everything stays on 127.0.0.1 / the local machine.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/supervisor/agent"
	"github.com/labeth/open-dso-core/supervisor/config"
	"github.com/labeth/open-dso-core/supervisor/fdinherit"
	"github.com/labeth/open-dso-core/supervisor/vxi11"

	"github.com/labeth/open-sds1000cml/ota/internal/gpmc"
)

// ---- fake gpmc reader (behind the gpmcReader seam) --------------------------

// TRLC-LINKS: REQ-SDS-027
type fakeGpmc struct {
	versionOK bool
	idle      bool // frozen fill counter when true
	stopSeen  *atomic.Bool

	mu              sync.Mutex
	sawStopAtVerify []bool // per VerifyVersion call: had the instrument received STOP yet?
}

// TRLC-LINKS: REQ-SDS-027
func (g *fakeGpmc) OK() bool { return true }

// TRLC-LINKS: REQ-SDS-027
func (g *fakeGpmc) VerifyVersion() (uint16, bool) {
	g.mu.Lock()
	if g.stopSeen != nil {
		g.sawStopAtVerify = append(g.sawStopAtVerify, g.stopSeen.Load())
	}
	g.mu.Unlock()
	if g.versionOK {
		return gpmc.VersionMagic, true
	}
	return 0xdead, false
}

// TRLC-LINKS: REQ-SDS-027
func (g *fakeGpmc) FillFrozen(_ int, _ time.Duration) (bool, []uint16, error) {
	if g.idle {
		return true, []uint16{42, 42, 42, 42}, nil
	}
	return false, []uint16{1, 2}, nil
}

// TRLC-LINKS: REQ-SDS-027
func (g *fakeGpmc) Read(_ uint8, _ uint16) (uint16, error) { return 0x008a, nil }

// TRLC-LINKS: REQ-SDS-027
func (g *fakeGpmc) verifiedAfterStop() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.sawStopAtVerify) > 0 && g.sawStopAtVerify[0]
}

// ---- fake VXI-11 instrument (real wire protocol on 127.0.0.1) ---------------

const (
	vxCreateLink  = 10
	vxDeviceWrite = 11
	vxDeviceRead  = 12
	vxDestroyLink = 23
)

// TRLC-LINKS: REQ-SDS-027
type fakeInstr struct {
	pmLn, coreLn net.Listener
	corePort     uint32
	readReply    string
	onCmd        func(cmd string) // called for every SCPI line, before replying

	mu  sync.Mutex
	got []string
}

// TRLC-LINKS: REQ-SDS-027
func vxReadRecord(c net.Conn) ([]byte, error) {
	var rm [4]byte
	if _, err := io.ReadFull(c, rm[:]); err != nil {
		return nil, err
	}
	buf := make([]byte, binary.BigEndian.Uint32(rm[:])&0x7fffffff)
	_, err := io.ReadFull(c, buf)
	return buf, err
}

// TRLC-LINKS: REQ-SDS-027
func vxWriteRecord(c net.Conn, body []byte) {
	var rm [4]byte
	binary.BigEndian.PutUint32(rm[:], 0x80000000|uint32(len(body)))
	_, _ = c.Write(append(rm[:], body...))
}

// TRLC-LINKS: REQ-SDS-027
func vxAcceptedReply(xid uint32, result []byte) []byte {
	b := make([]byte, 24)
	binary.BigEndian.PutUint32(b[0:], xid)
	binary.BigEndian.PutUint32(b[4:], 1) // REPLY
	// MSG_ACCEPTED(0), verf AUTH_NULL(0,0), accept_stat SUCCESS(0) all zero.
	return append(b, result...)
}

// TRLC-LINKS: REQ-SDS-027
func newFakeInstr(t *testing.T, readReply string, onCmd func(string)) *fakeInstr {
	t.Helper()
	pm, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	core, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeInstr{
		pmLn: pm, coreLn: core,
		corePort:  uint32(netip.MustParseAddrPort(core.Addr().String()).Port()),
		readReply: readReply,
		onCmd:     onCmd,
	}
	go f.servePortmap()
	go f.serveCore()
	t.Cleanup(func() { _ = pm.Close(); _ = core.Close() })
	return f
}

// TRLC-LINKS: REQ-SDS-027
func (f *fakeInstr) pmAddr() string { return f.pmLn.Addr().String() }

// TRLC-LINKS: REQ-SDS-027
func (f *fakeInstr) cmds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.got...)
}

// TRLC-LINKS: REQ-SDS-027
func (f *fakeInstr) servePortmap() {
	for {
		c, err := f.pmLn.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer func() { _ = c.Close() }()
			for {
				body, err := vxReadRecord(c)
				if err != nil {
					return
				}
				res := make([]byte, 4) // GETPORT -> core port
				binary.BigEndian.PutUint32(res, f.corePort)
				vxWriteRecord(c, vxAcceptedReply(binary.BigEndian.Uint32(body[0:4]), res))
			}
		}(c)
	}
}

// TRLC-LINKS: REQ-SDS-027
func (f *fakeInstr) serveCore() {
	for {
		c, err := f.coreLn.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer func() { _ = c.Close() }()
			for {
				body, err := vxReadRecord(c)
				if err != nil {
					return
				}
				xid := binary.BigEndian.Uint32(body[0:4])
				switch binary.BigEndian.Uint32(body[20:24]) { // proc
				case vxCreateLink:
					res := make([]byte, 16) // error=0, lid=1, abortPort, maxRecvSize
					binary.BigEndian.PutUint32(res[4:], 1)
					binary.BigEndian.PutUint32(res[12:], 0x800000)
					vxWriteRecord(c, vxAcceptedReply(xid, res))
				case vxDeviceWrite:
					// After the 40-byte call header: lid,io,lock,flags then opaque.
					data := body[40:]
					l := binary.BigEndian.Uint32(data[16:20])
					cmd := string(data[20 : 20+int(l)])
					f.mu.Lock()
					f.got = append(f.got, cmd)
					f.mu.Unlock()
					if f.onCmd != nil {
						f.onCmd(cmd)
					}
					res := make([]byte, 8) // error=0, size
					binary.BigEndian.PutUint32(res[4:], l)
					vxWriteRecord(c, vxAcceptedReply(xid, res))
				case vxDeviceRead:
					reply := []byte(f.readReply)
					res := make([]byte, 12+len(reply))
					binary.BigEndian.PutUint32(res[4:], 0x4) // reason END
					binary.BigEndian.PutUint32(res[8:], uint32(len(reply)))
					copy(res[12:], reply)
					vxWriteRecord(c, vxAcceptedReply(xid, res))
				case vxDestroyLink:
					vxWriteRecord(c, vxAcceptedReply(xid, make([]byte, 4)))
				default:
					vxWriteRecord(c, vxAcceptedReply(xid, make([]byte, 4)))
				}
			}
		}(c)
	}
}

// ---- seam swaps --------------------------------------------------------------

// TRLC-LINKS: REQ-SDS-027
func swapVxiDial(t *testing.T, fn func(string, time.Duration) (*vxi11.Client, error)) {
	t.Helper()
	old := vxi11Dial
	vxi11Dial = fn
	t.Cleanup(func() { vxi11Dial = old })
}

// dialFake routes factoryStop's fixed 127.0.0.1:111 portmapper dial to the
// fake instrument, asserting the production host is loopback (the factory
// SCPI service is only ever local).
// TRLC-LINKS: REQ-SDS-027
func dialFake(t *testing.T, f *fakeInstr) {
	t.Helper()
	swapVxiDial(t, func(host string, timeout time.Duration) (*vxi11.Client, error) {
		if host != "127.0.0.1" {
			t.Errorf("factoryStop dialed host %q, want 127.0.0.1", host)
		}
		return vxi11.DialAt(f.pmAddr(), "127.0.0.1", timeout)
	})
}

// TRLC-LINKS: REQ-SDS-027
func swapIdleTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := takeoverIdleTimeout
	takeoverIdleTimeout = d
	t.Cleanup(func() { takeoverIdleTimeout = old })
}

// captureReassert replaces the async network re-assert with a recorder.
// TRLC-LINKS: REQ-SDS-027
func captureReassert(t *testing.T) chan []string {
	t.Helper()
	ch := make(chan []string, 1)
	old := reassertNetworkFn
	reassertNetworkFn = func(_ *Board, preIPs []string) { ch <- preIPs }
	t.Cleanup(func() { reassertNetworkFn = old })
	return ch
}

// ---- environment -------------------------------------------------------------

// takeoverAgent builds an agent whose Gpmc node is a temp file this process
// has open (so New discovers a genuinely inherited fd) and whose watchdog is
// a plain writable temp file (Acquire arms instantly).
// TRLC-LINKS: REQ-SDS-027
func takeoverAgent(t *testing.T, g *fakeGpmc) (*agent.Agent, *Board, string) {
	t.Helper()
	dir := t.TempDir()
	gpmcPath := filepath.Join(dir, "gpmc.dev")
	wdPath := filepath.Join(dir, "watchdog.dev")
	for _, p := range []string{gpmcPath, wdPath} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("OTA_DIR", filepath.Join(dir, "ota"))
	t.Setenv("OTA_SLOT_ROOT", filepath.Join(dir, "slots"))
	t.Setenv("OTA_HEALTH_DIR", dir)
	t.Setenv("OTA_LISTEN", "")
	t.Setenv("OTA_NATS", "")
	t.Setenv("OTA_GPMC", gpmcPath)
	t.Setenv("OTA_WD_DEV", wdPath)
	if err := os.MkdirAll(filepath.Join(dir, "ota"), 0o755); err != nil {
		t.Fatal(err) // state.json home
	}

	f, err := os.Open(gpmcPath) // the "inherited" descriptor
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })

	b := New(config.Load(), LoadConfig())
	if b.gpmcFD < 0 {
		// TempDir behind a symlink can defeat the /proc readlink match; the
		// takeover gate only needs a valid fd number.
		b.gpmcFD = int(f.Fd())
	}
	b.gpmc = g
	a := agent.New(b.cfg, b, "test")
	t.Cleanup(a.DisarmWatchdog)
	return a, b, gpmcPath
}

// spawnGpmcHolder starts a process that (a) holds an open fd on the fake Gpmc
// node and (b) is NOT our descendant — `sh -c '... &'` orphans the sleep when
// sh exits — exactly the shape factoryCandidates must pick up and killFactory
// must kill. Returns once factoryCandidates actually reports it.
// TRLC-LINKS: REQ-SDS-027
func spawnGpmcHolder(t *testing.T, b *Board, path string) int {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "/bin/sh", "-c",
		`sleep 30 < "$0" > /dev/null 2>&1 & echo $!`, path).Output()
	if err != nil {
		t.Fatalf("spawn holder: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 1 {
		t.Fatalf("bad holder pid %q: %v", out, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, h := range b.factoryCandidates() {
			if h.PID == pid {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("holder pid=%d never showed up as a factory candidate (holders=%v)",
		pid, fdinherit.HoldersOf(path))
	return 0
}

// TRLC-LINKS: REQ-SDS-027
func stepIdx(steps []string, sub string) int {
	for i, s := range steps {
		if strings.Contains(s, sub) {
			return i
		}
	}
	return -1
}

// ---- the tests ----------------------------------------------------------------

// TRLC-LINKS: REQ-SDS-027
func TestTakeoverHappyPathOrderOfOperations(t *testing.T) {
	var stopSeen atomic.Bool
	g := &fakeGpmc{versionOK: true, idle: true, stopSeen: &stopSeen}
	a, b, gpmcPath := takeoverAgent(t, g)
	instr := newFakeInstr(t, "SAST STOP\n", func(cmd string) {
		if strings.HasPrefix(cmd, "STOP") {
			stopSeen.Store(true)
		}
	})
	dialFake(t, instr)
	reassert := captureReassert(t)
	pid := spawnGpmcHolder(t, b, gpmcPath)

	res := a.Takeover(agent.TakeoverOpts{})
	if !res.OK {
		t.Fatalf("takeover failed: %s\nsteps: %s", res.Err, res.Summary())
	}

	// The factory app was driven over its own SCPI service, in order:
	// momentary STOP, then TRMD STOP, then the SAST? diagnostic query.
	if got := instr.cmds(); len(got) != 3 ||
		got[0] != "STOP\n" || got[1] != "TRMD STOP\n" || got[2] != "SAST?\n" {
		t.Errorf("factory SCPI sequence = %q, want [STOP, TRMD STOP, SAST?]", got)
	}
	// Idle-confirm reads happened post-STOP, while the factory app was alive.
	if !g.verifiedAfterStop() {
		t.Error("idle-confirm read the bus before the factory STOP was sent")
	}

	// Order of operations, from the step log: STOP -> idle confirm ->
	// persist taken_over (point of no return, BEFORE any kill) -> SIGKILL ->
	// watchdog -> done.
	order := []string{
		"gate: inherited gpmc fd=",
		"factory STOP sent",
		"idle confirmed",
		"state persisted: taken_over=true",
		"SIGKILL pid=",
		"watchdog acquired",
		"takeover complete",
	}
	prev := -1
	for _, marker := range order {
		i := stepIdx(res.Steps, marker)
		if i < 0 {
			t.Fatalf("step %q missing; steps: %s", marker, res.Summary())
		}
		if i <= prev {
			t.Errorf("step %q out of order; steps: %s", marker, res.Summary())
		}
		prev = i
	}
	if stepIdx(res.Steps, fmt.Sprintf("candidate pid=%d", pid)) < 0 {
		t.Errorf("holder pid=%d not reported as candidate; steps: %s", pid, res.Summary())
	}

	// Outcomes: persisted state, dead factory holder, armed watchdog, and the
	// async network re-assert scheduled.
	if !a.TakenOver() {
		t.Error("taken_over not persisted")
	}
	deadline := time.Now().Add(3 * time.Second)
	for fdinherit.Alive(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if fdinherit.Alive(pid) {
		t.Errorf("factory holder pid=%d survived the kill", pid)
	}
	if !a.Watchdog().Armed {
		t.Error("watchdog not armed after takeover")
	}
	select {
	case <-reassert:
	case <-time.After(2 * time.Second):
		t.Error("reassertNetwork was not scheduled on the happy path")
	}

	// Idempotency: a second takeover is a no-op success.
	res2 := a.Takeover(agent.TakeoverOpts{})
	if !res2.OK || stepIdx(res2.Steps, "already taken over") < 0 {
		t.Errorf("second takeover not idempotent: %+v", res2)
	}
}

// TRLC-LINKS: REQ-SDS-027
func TestTakeoverRefusesWhenFactoryWontIdle(t *testing.T) {
	// STOP succeeds over the wire but the fill counter keeps advancing: the
	// engine never lands. Without force the takeover must refuse BEFORE the
	// point of no return: nothing persisted, nothing killed, no watchdog, no
	// network re-assert.
	g := &fakeGpmc{versionOK: true, idle: false}
	a, b, gpmcPath := takeoverAgent(t, g)
	instr := newFakeInstr(t, "SAST TRIG\n", nil)
	dialFake(t, instr)
	swapIdleTimeout(t, 400*time.Millisecond)
	reassert := captureReassert(t)
	pid := spawnGpmcHolder(t, b, gpmcPath)

	res := a.Takeover(agent.TakeoverOpts{})
	if res.OK {
		t.Fatalf("takeover must refuse when the engine won't idle; steps: %s", res.Summary())
	}
	if !strings.Contains(res.Err, "idle landing not confirmed") {
		t.Errorf("err = %q, want idle-landing refusal", res.Err)
	}
	if stepIdx(res.Steps, "factory STOP sent") < 0 {
		t.Errorf("refusal should come at the idle gate, after STOP; steps: %s", res.Summary())
	}
	if a.TakenOver() {
		t.Error("refusal must not persist taken_over")
	}
	if !fdinherit.Alive(pid) {
		t.Error("refusal must not kill the factory app")
	}
	if a.Watchdog().Armed {
		t.Error("refusal must not arm the watchdog")
	}
	select {
	case <-reassert:
		t.Error("reassertNetwork must not run on a refused takeover")
	default:
	}
}

// TRLC-LINKS: REQ-SDS-027
func TestTakeoverRefusesWhenFactoryStopUnreachable(t *testing.T) {
	// The factory SCPI service can't be reached (dead portmapper). Without
	// force this is a hard refusal at the STOP gate.
	g := &fakeGpmc{versionOK: true, idle: true}
	a, b, gpmcPath := takeoverAgent(t, g)
	swapVxiDial(t, func(_ string, _ time.Duration) (*vxi11.Client, error) {
		return nil, errors.New("vxi11: portmap dial: connection refused (test)")
	})
	reassert := captureReassert(t)
	pid := spawnGpmcHolder(t, b, gpmcPath)

	res := a.Takeover(agent.TakeoverOpts{})
	if res.OK {
		t.Fatalf("takeover must refuse when STOP cannot be commanded; steps: %s", res.Summary())
	}
	if !strings.Contains(res.Err, "could not command factory STOP") {
		t.Errorf("err = %q, want STOP-gate refusal", res.Err)
	}
	if a.TakenOver() || !fdinherit.Alive(pid) {
		t.Error("STOP-gate refusal must leave the device untouched")
	}
	select {
	case <-reassert:
		t.Error("reassertNetwork must not run on a refused takeover")
	default:
	}
}

// TRLC-LINKS: REQ-SDS-027
func TestTakeoverForcePartialFailureStillReassertsNetwork(t *testing.T) {
	// Force is the dead-factory escape hatch: STOP fails AND the fill counter
	// never freezes, but the sequence continues past the point of no return —
	// and the contract is that the post-kill network re-assert is scheduled
	// regardless of those partial failures. The FPGA is still this board's.
	g := &fakeGpmc{versionOK: true, idle: false}
	a, b, gpmcPath := takeoverAgent(t, g)
	swapVxiDial(t, func(_ string, _ time.Duration) (*vxi11.Client, error) {
		return nil, errors.New("vxi11: portmap dial: connection refused (test)")
	})
	swapIdleTimeout(t, 300*time.Millisecond)
	reassert := captureReassert(t)
	pid := spawnGpmcHolder(t, b, gpmcPath)

	res := a.Takeover(agent.TakeoverOpts{Force: true})
	if !res.OK {
		t.Fatalf("forced takeover failed: %s\nsteps: %s", res.Err, res.Summary())
	}
	if stepIdx(res.Steps, "force: continuing without STOP") < 0 ||
		stepIdx(res.Steps, "force: continuing without idle confirm") < 0 {
		t.Errorf("force fallthroughs missing; steps: %s", res.Summary())
	}
	if !a.TakenOver() {
		t.Error("forced takeover must persist taken_over")
	}
	deadline := time.Now().Add(3 * time.Second)
	for fdinherit.Alive(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if fdinherit.Alive(pid) {
		t.Errorf("factory holder pid=%d survived the forced kill", pid)
	}
	select {
	case <-reassert:
	case <-time.After(2 * time.Second):
		t.Error("reassertNetwork must run even when STOP/idle-confirm failed under force")
	}
}

// Force never takes over another board: an FPGA that never reads this
// board's version (an SDS1000DL+ with a CML+ stick) is refused, forced or not,
// and the factory app is left alive.
// TRLC-LINKS: REQ-SDS-027
func TestTakeoverForceRefusesAnotherBoard(t *testing.T) {
	g := &fakeGpmc{versionOK: false, idle: true}
	a, b, gpmcPath := takeoverAgent(t, g)
	swapVxiDial(t, func(_ string, _ time.Duration) (*vxi11.Client, error) {
		return nil, errors.New("vxi11: portmap dial: connection refused (test)")
	})
	swapIdleTimeout(t, 300*time.Millisecond)
	reassert := captureReassert(t)
	pid := spawnGpmcHolder(t, b, gpmcPath)

	res := a.Takeover(agent.TakeoverOpts{Force: true})
	if res.OK {
		t.Fatalf("forced takeover of another board must refuse; steps: %s", res.Summary())
	}
	if !strings.Contains(res.Err, "not this board's") {
		t.Errorf("err = %q, want the identity refusal", res.Err)
	}
	if a.TakenOver() || !fdinherit.Alive(pid) {
		t.Error("identity refusal must leave the device untouched")
	}
	select {
	case <-reassert:
		t.Error("reassertNetwork must not run on a refused takeover")
	default:
	}
}

// A takeover whose taken_over cannot be persisted stops before the kill and
// leaves the agent not taken over: a taken_over held only in memory makes the
// supervisor reclaim the bus (kill the factory app) with no watchdog armed.
// TRLC-LINKS: REQ-SDS-027, REQ-SDS-104
func TestTakeoverPersistFailureLeavesStateUntaken(t *testing.T) {
	g := &fakeGpmc{versionOK: true, idle: true}
	a, _, _ := takeoverAgent(t, g)
	if err := os.RemoveAll(os.Getenv("OTA_DIR")); err != nil { // the state file's directory is gone
		t.Fatal(err)
	}
	swapIdleTimeout(t, 400*time.Millisecond)
	captureReassert(t)

	res := a.Takeover(agent.TakeoverOpts{})
	if res.OK || !strings.Contains(res.Err, "persist state") {
		t.Fatalf("takeover with an unwritable state: ok=%v err=%q", res.OK, res.Err)
	}
	if a.TakenOver() {
		t.Error("taken_over held in memory although the stick did not take it")
	}
	if a.Watchdog().Armed {
		t.Error("a failed takeover armed the watchdog")
	}
}

// A stick that has taken over and is moved to another model kills nothing
// there: the version never reads as this board's, so the factory app keeps
// the scope. On its own board the reclaim kills, idle or not, and also when
// our app left an image of its own in the FPGA: one this process launched,
// one an earlier agent left running, or one launched since power-on that has
// ended.
// TRLC-LINKS: REQ-SDS-027
func TestReclaimLeavesAnotherModelAlone(t *testing.T) {
	swapVxiDial(t, func(_ string, _ time.Duration) (*vxi11.Client, error) {
		return nil, errors.New("vxi11: portmap dial: connection refused (test)")
	})
	swapIdleTimeout(t, 300*time.Millisecond)
	for _, c := range []struct {
		name                string
		ours, idle, started bool
		adopted, before     bool
		foreign             bool
	}{
		{name: "another model", idle: true, foreign: true},
		{name: "our board", ours: true, idle: true},
		{name: "our board, not idle", ours: true},
		{name: "our image in the FPGA", idle: true, started: true},
		{name: "an adopted app's image in the FPGA", idle: true, adopted: true},
		{name: "the image of an earlier agent's app that ended", idle: true, before: true},
	} {
		_, b, gpmcPath := takeoverAgent(t, &fakeGpmc{versionOK: c.ours, idle: c.idle})
		app := 0
		if c.adopted {
			app = spawnSlotApp(t, b, gpmcPath)
		}
		if c.before {
			New(b.cfg, b.bc).LaunchEnv()
		}
		if c.started {
			b.LaunchEnv()
		}
		pid := spawnGpmcHolder(t, b, gpmcPath)
		res := &agent.TakeoverResult{Candidates: b.VendorHolders()}
		b.Reclaim(res)
		for end := time.Now().Add(3 * time.Second); !c.foreign && fdinherit.Alive(pid) && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
		if res.Foreign != c.foreign || fdinherit.Alive(pid) != c.foreign {
			t.Errorf("%s: foreign %v, factory app alive %v; %s", c.name, res.Foreign, fdinherit.Alive(pid), res.Summary())
		}
		if app > 0 && !fdinherit.Alive(app) {
			t.Errorf("%s: our own app was killed", c.name)
		}
	}
}

// An agent that has not inherited the bus kills nothing on a scope that is
// marked taken over: not even STOP is sent, and the log says why. A scope
// without its factory app and without the descriptor is dead until power-on.
// TRLC-LINKS: REQ-SDS-027
func TestReclaimWithoutTheBusKillsNothing(t *testing.T) {
	stopped := false
	swapVxiDial(t, func(_ string, _ time.Duration) (*vxi11.Client, error) {
		stopped = true
		return nil, errors.New("vxi11: portmap dial: connection refused (test)")
	})
	_, b, gpmcPath := takeoverAgent(t, &fakeGpmc{versionOK: true, idle: true})
	pid := spawnGpmcHolder(t, b, gpmcPath)
	b.gpmcFD = -1
	res := &agent.TakeoverResult{Candidates: b.VendorHolders()}
	b.Reclaim(res)
	time.Sleep(200 * time.Millisecond)
	if !res.Foreign || !fdinherit.Alive(pid) || stopped {
		t.Errorf("foreign %v, factory app alive %v, STOP sent %v", res.Foreign, fdinherit.Alive(pid), stopped)
	}
	if !strings.Contains(res.Summary(), "no inherited /dev/Gpmc") {
		t.Errorf("the reason is missing: %q", res.Summary())
	}
}

// spawnSlotApp starts a program from slot A that holds path open and is no
// child of this process, as an app that an earlier agent left running.
// TRLC-LINKS: REQ-SDS-027
func spawnSlotApp(t *testing.T, b *Board, path string) int {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	prog, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	// Named sleep, as the program may be one that goes by its name.
	bin := filepath.Join(b.cfg.SlotRoot, "A", "sleep")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, prog, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", `"$1" 30 < "$0" > /dev/null 2>&1 & echo $!`, path, bin).Output()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	for end := time.Now().Add(5 * time.Second); !b.ourAppHoldsBus(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the slot's program is not seen on the bus")
		}
	}
	return pid
}

// A reclaim that kills the factory app looks after the network as a takeover
// does; one that finds nothing to kill leaves it alone.
// TRLC-LINKS: REQ-SDS-027
func TestReclaimLooksAfterTheNetwork(t *testing.T) {
	swapVxiDial(t, func(_ string, _ time.Duration) (*vxi11.Client, error) {
		return nil, errors.New("vxi11: portmap dial: connection refused (test)")
	})
	ch := make(chan []string, 2)
	old := reassertNetworkFn
	reassertNetworkFn = func(_ *Board, ips []string) { ch <- ips }
	t.Cleanup(func() { reassertNetworkFn = old })
	for _, holder := range []bool{true, false} {
		_, b, gpmcPath := takeoverAgent(t, &fakeGpmc{versionOK: true, idle: true})
		if holder {
			spawnGpmcHolder(t, b, gpmcPath)
		}
		b.Reclaim(&agent.TakeoverResult{Candidates: b.VendorHolders()})
		select {
		case <-ch:
			if !holder {
				t.Error("nothing was killed and the network is changed")
			}
		case <-time.After(time.Second):
			if holder {
				t.Error("the address is not looked after")
			}
		}
	}
}
