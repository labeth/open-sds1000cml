// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/simboard"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/scopeapp"
	"github.com/labeth/open-dso-core/scpi/host"
	"github.com/labeth/open-dso-core/siggen"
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
	start := func() (env *scopeapp.Env, worker int, stop func(), done <-chan error) {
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
				if _, pid, ok := strings.Cut(fmt.Sprintf(f, a...), "pid="); ok {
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
			o.Started = func(e *scopeapp.Env) { envs <- e }
			end <- scopeapp.Run(ctx, workerBoard{sim, d, tok, &reads}, o)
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

// captures waits for new captures.
// TRLC-LINKS: REQ-SDS-001
func captures(t *testing.T, env *scopeapp.Env) {
	t.Helper()
	from := env.Model.Snapshot().Published
	for end := time.Now().Add(time.Minute); env.Model.Snapshot().Published < from+3; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no captures")
		}
	}
}
