// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/simboard"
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
}

type workerAcquirer struct {
	hal.Acquirer
	bus *bus.Dev
}

type workerPlatform struct {
	hal.Platform
	token string
}

// TRLC-LINKS: REQ-SDS-001
func (b workerBoard) Acquirer() hal.Acquirer { return workerAcquirer{b.Board.Acquirer(), b.bus} }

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
	if _, err := a.bus.Read(1, 0); err != nil {
		return err
	}
	return a.Acquirer.Arm()
}

// AutoWait is the simulated board's.
// TRLC-LINKS: REQ-SDS-001
func (a workerAcquirer) AutoWait() time.Duration {
	if w, ok := a.Acquirer.(hal.AutoWaiter); ok {
		return w.AutoWait()
	}
	return engine.SettingsPollEvery
}

// The application over a real worker process that is killed, or that hangs: it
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
			err := d.StartWorker(os.Args[0], func(f string, a ...any) {
				if s := fmt.Sprintf(f, a...); strings.Contains(s, "pid=") {
					_, _ = fmt.Sscanf(s[strings.Index(s, "pid="):], "pid=%d", &worker)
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
			end <- scopeapp.Run(ctx, workerBoard{sim, d, tok}, o)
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
	for name, sig := range map[string]syscall.Signal{"killed": syscall.SIGKILL, "hangs": syscall.SIGSTOP} {
		env, worker, _, done := start()
		tb, ok := env.Model.SetTdiv(200e-6)
		if !ok {
			t.Fatal("no 200 us/div")
		}
		if err := syscall.Kill(worker, sig); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: the application ended without an error", name)
			}
		case <-time.After(time.Minute):
			t.Fatalf("%s: the application goes on without a worker", name)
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
