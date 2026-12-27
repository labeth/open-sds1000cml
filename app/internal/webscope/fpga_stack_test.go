// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/testenv"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

type contextFPGAStackScope struct {
	fakeScope
	seen context.Context //nolint:containedctx // the fake keeps the context the handler passed, for the test to inspect
}

// TRLC-LINKS: REQ-SDS-141
func (f *contextFPGAStackScope) FPGAStack(ctx context.Context, _ engine.FPGAStackRequest) (engine.FPGAStackResult, error) {
	f.seen = ctx
	return engine.FPGAStackResult{}, nil
}

// TRLC-LINKS: REQ-SDS-141
func TestFPGAStackUsesRequestLifetime(t *testing.T) {
	f := &contextFPGAStackScope{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/superres/fpga", strings.NewReader(`{"records":20}`)).WithContext(ctx)
	w := httptest.NewRecorder()
	newServer(f, nil, nil, nil).Handler().ServeHTTP(w, r)
	if w.Code != 200 || f.seen == nil {
		t.Fatalf("request: %d %s", w.Code, w.Body.String())
	}
	if _, ok := f.seen.Deadline(); ok {
		t.Fatal("large progressing stack received a fixed session deadline")
	}
	cancel()
	select {
	case <-f.seen.Done():
	default:
		t.Fatal("request cancellation did not propagate")
	}
}

// TRLC-LINKS: REQ-SDS-141
func TestFPGAStackBrowserCancel(t *testing.T) {
	testenv.NeedNode(t)
	if out, err := exec.CommandContext(t.Context(), "node", "fpga_cancel.test.cjs").CombinedOutput(); err != nil {
		t.Fatalf("FPGA cancel: %v\n%s", err, out)
	}
}

// The template of a stack is made from samples: a picture of minima and maxima has the
// two taking turns, and no true crossing would match it.
// TRLC-LINKS: REQ-SDS-141
func TestNoTemplateFromMinimaAndMaxima(t *testing.T) {
	codes := make([]uint8, 1000)
	for i := range codes {
		codes[i] = uint8(100 + 50*(i&1))
	}
	f := &sample.Frame{SampleS: 1e-6, TriggerAt: 500, Content: sample.PeakPairs, Traces: []sample.Trace{{Codes8: codes, Valid: len(codes)}}}
	s := newServer(&fakeScope{frame: f}, nil, nil, nil)
	var cfg engine.FPGAStackRequest
	cfg.Stack.Level = 125
	if _, err := s.frameTemplate(cfg, 64, 0); err == nil || !strings.Contains(err.Error(), "faster timebase") {
		t.Errorf("a template from pairs: %v", err)
	}
}
