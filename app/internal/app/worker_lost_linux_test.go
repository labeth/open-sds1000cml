// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/decodedlines"
	"github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/simboard"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/scopeapp"
	"github.com/labeth/open-dso-core/scpi/host"
	"github.com/labeth/open-dso-core/siggen"
	"github.com/labeth/open-dso-core/streamview"
	"github.com/labeth/open-dso-core/streamwire"
	"github.com/labeth/open-dso-core/uimodel/panel"
	scope "github.com/labeth/open-sds1000cml/app"
	"github.com/labeth/open-sds1000cml/app/internal/bus"
)

// The package's tests start this program again as the acquisition worker, as
// the application does (bus.Dev.StartWorker).
// TRLC-LINKS: REQ-SDS-001
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "--acquisition-worker" {
		outliveStop() // as Worker does
		answerCalls(4)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// lostLine is what the log last said of a lost worker.
var lostLine atomic.Pointer[string]

// lostSays is that line: the memory, both processes, the thread that started the
// worker, and the look before, when both were there.
var lostSays = regexp.MustCompile(`now MemFree \d+ kB, to be had \d+ kB; app oom_score \d+ VmRSS \d+ kB; worker .*; the thread that started it is alive; [\d.]+ s before: MemFree .* worker oom_score \d+ VmRSS \d+ kB$`)

// answerCalls is a worker without a GPMC: it answers each call on the socket fd
// with as many bytes of ones as were asked for.
// TRLC-LINKS: REQ-SDS-001
func answerCalls(fd int) {
	buf := make([]byte, 1<<16)
	for {
		n, err := syscall.Read(fd, buf)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || n < 24 {
			return
		}
		want := int(binary.LittleEndian.Uint32(buf[16:]))
		buf[10] = 0
		for i := range want {
			buf[24+i] = 1
		}
		if _, err := syscall.Write(fd, buf[:24+want]); err != nil {
			return
		}
	}
}

// workerBoard is the simulated board whose captures go through the worker.
type workerBoard struct {
	*simboard.Board
	bus   *bus.Dev
	token string
	reads *atomic.Bool // the worker serves the reads of a record; else the arms
}

type workerAcquirer struct {
	hal.Acquirer
	b workerBoard
}

type workerReadout struct {
	hal.Readout
	b workerBoard
}

type workerPlatform struct {
	hal.Platform
	token string
}

// TRLC-LINKS: REQ-SDS-001
func (b workerBoard) Acquirer() hal.Acquirer { return workerAcquirer{b.Board.Acquirer(), b} }

// TRLC-LINKS: REQ-SDS-001
func (b workerBoard) Readout() hal.Readout { return workerReadout{b.Board.Readout(), b} }

// TRLC-LINKS: REQ-SDS-001
func (b workerBoard) Platform() hal.Platform { return workerPlatform{b.Board.Platform(), b.token} }

// TRLC-LINKS: REQ-SDS-001
func (p workerPlatform) Handover() hal.Handover {
	h := p.Platform.Handover()
	h.HealthTok = p.token
	return h
}

// TRLC-LINKS: REQ-SDS-001
func (a workerAcquirer) Arm() error {
	if !a.b.reads.Load() {
		if _, err := a.b.bus.Read(1, 0); err != nil {
			return err
		}
	}
	return a.Acquirer.Arm()
}

// TRLC-LINKS: REQ-SDS-001
func (r workerReadout) Read(ctx context.Context, req hal.ReadRequest, dst []*sample.Frame, yield func()) error {
	if r.b.reads.Load() {
		if _, err := r.b.bus.Read(1, 0); err != nil {
			return err
		}
	}
	return r.Readout.Read(ctx, req, dst, yield)
}

// AutoWait is the simulated board's.
// TRLC-LINKS: REQ-SDS-001
func (a workerAcquirer) AutoWait() time.Duration {
	if w, ok := a.Acquirer.(hal.AutoWaiter); ok {
		return w.AutoWait()
	}
	return engine.SettingsPollEvery
}

// The application over a real worker process that is killed, or that hangs while
// it arms or reads a record: it says that no captures come where it hangs, and
// ends with the worker's error, so that the agent starts it again, and the next
// one captures with the setup it had.
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-002, REQ-SDS-167
func TestALostWorkerEndsTheApplication(t *testing.T) {
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	sim, err := simboard.New(simboard.Config{Profile: prof, Signals: siggen.NewBank(2)})
	if err != nil {
		t.Fatal(err)
	}
	tok := t.TempDir() + "/app.health"
	var reads atomic.Bool
	start := func() (*scopeapp.Env, int, func(), <-chan error) { return startOnWorker(t, sim, tok, &reads, nil) }
	{ // stopped by the agent, with its worker: no fault
		env, worker, stop, done := start()
		if err := syscall.Kill(worker, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		captures(t, env)
		stop()
		if err := <-done; err != nil {
			t.Errorf("stopped with its worker: %v", err)
		}
		env, _, stop, done = start()
		if n := env.Model.Snapshot().Notice; n != "" {
			t.Errorf("after a stop it says %q", n)
		}
		stop()
		if err := <-done; err != nil {
			t.Errorf("stopped again: %v", err)
		}
	}
	for _, c := range []struct {
		name  string
		sig   syscall.Signal
		reads bool
	}{{"killed", syscall.SIGKILL, false}, {"hangs as it arms", syscall.SIGSTOP, false}, {"hangs in a read", syscall.SIGSTOP, true}} {
		name := c.name
		reads.Store(c.reads)
		env, worker, _, done := start()
		tb, ok := env.Model.SetTdiv(200e-6)
		if !ok {
			t.Fatal("no 200 us/div")
		}
		if err := syscall.Kill(worker, c.sig); err != nil {
			t.Fatal(err)
		}
		told := false
		for end := time.Now().Add(time.Minute); ; {
			select {
			case err := <-done:
				if err == nil {
					t.Errorf("%s: the application ended without an error", name)
				}
			case <-time.After(20 * time.Millisecond):
				told = told || env.Model.Snapshot().CaptureFault
				if time.Now().After(end) {
					t.Fatalf("%s: the application goes on without a worker", name)
				}
				continue
			}
			break
		}
		if !told && c.sig == syscall.SIGSTOP {
			t.Errorf("%s: the screen shows live captures until the end", name)
		}
		if l := lostLine.Swap(nil); l == nil || !lostSays.MatchString(*l) {
			t.Errorf("%s: the log does not say what there was: %v", name, l)
		} else {
			t.Log(*l)
		}
		env, _, stop, done := start()
		if st := env.Model.Snapshot(); !st.Running || st.TdivS != tb.TdivS {
			t.Errorf("%s: again with running %v, %g s/div", name, st.Running, st.TdivS)
		}
		stop()
		if err := <-done; err != nil {
			t.Errorf("%s: asked to end: %v", name, err)
		}
	}
}

// startOnWorker runs the application over sim and a worker process of its own; with
// a source its decoded streams are that one's.
// TRLC-LINKS: REQ-SDS-001
func startOnWorker(t *testing.T, sim *simboard.Board, tok string, reads *atomic.Bool, source func(*bus.Dev) streamview.Source) (env *scopeapp.Env, worker int, stop func(), done <-chan error) {
	t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = null.Close() })
	d, err := bus.New(int(null.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	c := deviceComposition(t)
	c.bus = d
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	end, envs, up := make(chan error, 1), make(chan *scopeapp.Env, 1), make(chan error, 1)
	go func() { // the worker's life is this goroutine's thread's
		self, err := os.Executable()
		if err != nil {
			t.Error(err)
		}
		err = d.StartWorker(self, func(f string, a ...any) {
			line := fmt.Sprintf(f, a...)
			if strings.Contains(line, "is lost") {
				lostLine.Store(&line)
			}
			if _, pid, ok := strings.Cut(line, "pid="); ok {
				_, _ = fmt.Sscan(pid, &worker)
			}
		})
		if up <- err; err != nil {
			return
		}
		o := c.options()
		o.Logf, o.Mark = t.Logf, func(string) {}
		o.MemoryLimit, o.SCPIHost, o.Listen = 0, host.Config{}, ""
		o.Display.Open = nil
		if source != nil {
			ui := o.UI
			o.UI = func(env *scopeapp.Env) (*panel.Controller, error) {
				pc, err := ui(env)
				if err == nil {
					pc.SetDecodeStream(streamview.New(source(d), t.Logf))
				}
				return pc, err
			}
		}
		o.Started = func(e *scopeapp.Env) { envs <- e }
		end <- scopeapp.Run(ctx, workerBoard{sim, d, tok, reads}, o)
	}()
	if err := <-up; err != nil {
		t.Fatal(err)
	}
	select {
	case env = <-envs:
	case err := <-end:
		t.Fatal(err)
	}
	captures(t, env)
	return env, worker, cancel, end
}

// workerStream is a decoded stream the worker reads, refused while the scope is
// short of memory.
type workerStream struct {
	bus   *bus.Dev
	short *atomic.Bool
}

// TRLC-LINKS: REQ-SDS-018, REQ-SDS-035
func (s workerStream) StreamRoom() error {
	if s.short.Load() {
		return hal.RefuseNow("stream", "a stream needs 11 MB of memory, and the scope has 8 MB to spare")
	}
	return nil
}

// TRLC-LINKS: REQ-SDS-018
func (s workerStream) BeginDecodedStream(context.Context, engine.SerialParams, engine.StreamTrigger, int) (streamview.ID, error) {
	return streamview.ID{Epoch: 1, Record: 1}, s.StreamRoom()
}

// TRLC-LINKS: REQ-SDS-018
func (s workerStream) ReadDecodedLines(context.Context, streamview.ID, int, bool) (decodedlines.Batch, bool, error) {
	_, err := s.bus.Read(1, 0)
	return decodedlines.Batch{}, true, err
}

// TRLC-LINKS: REQ-SDS-018
func (s workerStream) DecodedCaptureStatus(context.Context, streamview.ID) (streamview.Status, error) {
	return streamview.Status{}, nil
}

// TRLC-LINKS: REQ-SDS-018
func (s workerStream) FreezeDecodedStream(context.Context, streamview.ID) (streamview.Status, bool, error) {
	return streamview.Status{}, false, nil
}

// TRLC-LINKS: REQ-SDS-018
func (s workerStream) ReadDecodedBatchInto(context.Context, streamview.ID, []decodedlines.Event) (int, error) {
	return 0, nil
}

// TRLC-LINKS: REQ-SDS-018
func (s workerStream) EndDecodedCapture(context.Context, streamview.ID) error { return nil }

// A decoded stream whose worker is killed runs again after the application was
// started again, or is refused with the reason while the scope is short of memory
// and runs once that is back. (On the scope it stood at FAIL after the restart.)
// TRLC-LINKS: REQ-SDS-001, REQ-SDS-018, REQ-SDS-035
func TestAStreamRunsAgainAfterItsWorkerWasKilled(t *testing.T) {
	t.Run("with the memory for it", func(t *testing.T) { aStreamAfterItsWorkerWasKilled(t, false) })
	t.Run("short of memory", func(t *testing.T) { aStreamAfterItsWorkerWasKilled(t, true) })
}

// TRLC-LINKS: REQ-SDS-001, REQ-SDS-018, REQ-SDS-035
func aStreamAfterItsWorkerWasKilled(t *testing.T, isShort bool) {
	t.Helper()
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	bank := siggen.NewBank(2)
	if err := bank.SetBus(siggen.Bus{Kind: "uart", Lines: map[string]int{"tx": 0}, Rate: 115200, Vpp: 3, Offset: 1.5, Opts: map[string]string{"data": "48656c6c6f"}}); err != nil {
		t.Fatal(err)
	}
	sim, err := simboard.New(simboard.Config{Profile: prof, Signals: bank})
	if err != nil {
		t.Fatal(err)
	}
	tok := t.TempDir() + "/app.health"
	var reads, short atomic.Bool
	start := func() (*scopeapp.Env, int, func(), <-chan error) {
		return startOnWorker(t, sim, tok, &reads, func(d *bus.Dev) streamview.Source { return workerStream{bus: d, short: &short} })
	}
	state := func(env *scopeapp.Env, want streamwire.State) streamwire.View {
		t.Helper()
		for end := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
			v, _ := env.UI.StreamStatus()
			if v.State == want {
				return v
			}
			if time.Now().After(end) {
				t.Fatalf("the stream is %+v, want %v", v, want)
			}
		}
	}
	env, worker, _, done := start()
	for _, row := range [][2]string{{"time.tdiv", "200us"}, {"ch1.vdiv", "1V"}, {"bus.protocol", "UART"}, {"bus.baud", "115200"}, {"bus.stream", "On"}} {
		if res := env.UI.SheetSet(row[0], nil, row[1]); !res.OK {
			t.Fatalf("%v: %s", row, res.Error)
		}
	}
	state(env, streamwire.Streaming)
	short.Store(isShort)
	if err := syscall.Kill(worker, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Error("the application ended without an error")
	}
	env, _, stop, done := start()
	if isShort {
		if v := state(env, streamwire.Failed); !v.Waits || !strings.Contains(v.Err, "11 MB of memory") {
			t.Errorf("refused without the reason: %+v", v)
		}
		short.Store(false)
	}
	state(env, streamwire.Streaming)
	stop()
	if err := <-done; err != nil {
		t.Errorf("asked to end: %v", err)
	}
}

// captures waits for new captures.
// TRLC-LINKS: REQ-SDS-001
func captures(t *testing.T, env *scopeapp.Env) {
	t.Helper()
	from := env.Model.Snapshot().Published
	for end := time.Now().Add(time.Minute); env.Model.Snapshot().Published < from+3; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			st := env.Model.Snapshot()
			t.Fatalf("no captures: running %v, notice %q", st.Running, st.Notice)
		}
	}
}
