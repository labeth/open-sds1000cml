// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/testenv"
)

// A setting changed outside the page, over SCPI, running and stopped: at no
// paint does the page show it beside numbers worked out with the one before.
// (A coupling changed on a stopped scope stood for 0.5 s beside the mean of
// before.)
// TRLC-LINKS: REQ-SDS-163, REQ-SDS-164
func TestNoPaintPairsASettingWithOldNumbersBrowser(t *testing.T) {
	testenv.NeedNode(t)
	r := newRecordRig(t, func(_ uint32, ns float64) float64 { return 20 + 30*math.Sin(ns/800) })
	to, err := url.Parse(r.url)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /outside", func(_ http.ResponseWriter, q *http.Request) {
		line, _ := io.ReadAll(q.Body)
		r.c.scpi.HandleLine(append(line, '\n'))
	})
	mux.Handle("/", httputil.NewSingleHostReverseProxy(to))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	r.c.scpi.HandleLine([]byte("C1:VDIV 1V\n"))
	r.c.scpi.HandleLine([]byte("TDIV 2US\n"))
	cmd := exec.CommandContext(t.Context(), "node", "outdated_browser.mjs", srv.URL) //nolint:gosec // G204: the test's own server
	cmd.Dir = testenv.WebDir(t)
	out, err := cmd.CombinedOutput()
	t.Logf("outdated_browser.mjs:\n%s", out)
	switch {
	case strings.Contains(string(out), "SKIP:"):
		testenv.SkipBrowser(t, "%s", strings.TrimSpace(string(out)))
	case err != nil:
		t.Fatalf("outdated_browser.mjs: %v", err)
	case !strings.Contains(string(out), "ALL PASS"):
		t.Fatal("outdated_browser.mjs did not report ALL PASS")
	}
}
