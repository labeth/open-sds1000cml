// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/simboard"
	"github.com/labeth/open-dso-core/scopeapp"
	"github.com/labeth/open-dso-core/scpi/host"
	"github.com/labeth/open-dso-core/siggen"

	scope "github.com/labeth/open-sds1000cml/app"
)

// faultyBoard is a simulated board under the supervisor whose service, run by
// the acquisition's owner, panics once bad is set.
type faultyBoard struct {
	hal.Board
	token string
	bad   atomic.Bool
}

func (b *faultyBoard) Platform() hal.Platform { return faultyPlatform{b.Board.Platform(), b} }

type faultyPlatform struct {
	hal.Platform
	b *faultyBoard
}

func (p faultyPlatform) Handover() hal.Handover {
	h := p.Platform.Handover()
	h.HealthTok = p.b.token
	return h
}

func (p faultyPlatform) Service() {
	if p.b.bad.Load() {
		panic("service fault")
	}
	p.Platform.Service()
}

// An acquisition owner that panics is parked: the process, which holds the
// descriptors the supervisor gave it, goes on and answers, and its health
// token stops, on which the supervisor recovers it.
// TRLC-LINKS: REQ-SDS-006
func TestAPanickedOwnerIsParkedForTheSupervisor(t *testing.T) {
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	sim, err := simboard.New(simboard.Config{Profile: prof, Signals: siggen.NewBank(2)})
	if err != nil {
		t.Fatal(err)
	}
	b := &faultyBoard{Board: sim, token: filepath.Join(t.TempDir(), "health")}
	o := deviceComposition(t).options()
	panicked := make(chan struct{}, 1)
	o.Logf = func(f string, _ ...any) {
		if strings.HasPrefix(f, "engine: PANIC") {
			panicked <- struct{}{}
		}
	}
	o.Mark = func(string) {}
	o.MemoryLimit, o.SCPIHost, o.Listen = 0, host.Config{}, ""
	o.Display.Open = nil
	handler := make(chan http.Handler, 1)
	o.Serve = func(h http.Handler) { handler <- h }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- scopeapp.Run(ctx, b, o) }()
	web := <-handler
	for { // the token comes while the owner runs
		if _, err := os.Stat(b.token); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	b.bad.Store(true)
	<-panicked
	time.Sleep(200 * time.Millisecond) // a token being written as it parked
	if err := os.Remove(b.token); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond) // three tokens' time
	if _, err := os.Stat(b.token); err == nil {
		t.Error("the health token goes on although the owner is parked")
	}
	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("the status answers %d", rec.Code)
	}
	select {
	case err := <-done:
		t.Fatalf("the application ended with its owner: %v", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// The scope has a name: a setup another scope saved is known as one, and its trigger
// level's code and record depth are not taken for this hardware's.
// TRLC-LINKS: REQ-SDS-167
func TestTheScopeHasAName(t *testing.T) {
	if got := deviceComposition(t).options().Name; got != "open-sds1000cml" {
		t.Errorf("name %q", got)
	}
}
