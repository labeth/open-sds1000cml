// ENGMODEL-OWNER-UNIT: FU-APP-SCPI

package scpi

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	inst "github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/uimodel/panel"
	"github.com/labeth/open-sds1000-board/analog"
	scope "github.com/labeth/open-sds1000cml/app"
	"github.com/labeth/open-sds1000cml/app/internal/board"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
)

// nullSPI is the front end's SPI without hardware.
type nullSPI struct{}

// TRLC-LINKS: REQ-SDS-024
func (nullSPI) WriteRelay(uint32) error { return nil }

// TRLC-LINKS: REQ-SDS-024
func (nullSPI) WriteGain(_, _ uint8) error { return nil }

// framed is a scope's controls with a fixed published frame.
type framed struct {
	inst.Controls
	f *sample.Frame
}

// TRLC-LINKS: REQ-SDS-024
func (s framed) WithFrame(fn func(*sample.Frame)) { fn(asPublished(s.f)) }

// modelHandler is the dialect over the instrument model alone, as the
// core's HAL cycle runs the scope: HALScope's controls over the board, the
// front end
// keeping its offset codes beside the model and the levels over them.
func modelHandler(tb testing.TB) *Handler {
	tb.Helper()
	h, _, _ := modelParts(tb, goldenScope().frame)
	return h
}

// modelParts is modelHandler showing f, with the scope and the front end under it.
func modelParts(tb testing.TB, f *sample.Frame) (*Handler, *panel.HALScope, *analog.FrontEnd) {
	tb.Helper()
	m := inst.New(board.PowerOn(2), nil)
	m.SetTimebases(engine.SupportedTdivs())
	codes := board.NewModelCodes(m)
	fe := analog.New(nullSPI{}, func(time.Duration) {}, nil)
	fe.OnOffset(codes.SetOffsetDAC)
	lv := board.New(codes, fe)
	lv.Project(m)
	m.OnTrigType(inst.CarryTrigger)
	m.OnTrigType(lv.ShareTrigger) // one comparator for every type, as the device composes it
	m.OnTrigSlope(board.KeepSlope)
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		tb.Fatal(err)
	}
	b := acq.New(acq.Config{})
	b.SetProfile(prof)
	b.SetFrontEnd(fe)
	s := panel.NewHALScope(m, b, "")
	return dualParts(tb, framed{s.Engine(), f}, fe, lv), s, fe
}

// panelHandler is modelHandler with the scope's own panel as its display; both
// channels' codes are code's, 2000 of them on a screen of 20 us.
func panelHandler(tb testing.TB, code func(i int) uint8) (*Handler, *panel.Controller) {
	tb.Helper()
	f := goldenScope().frame
	f.Snapshot.TdivS = 2e-6
	for ch := range f.Traces {
		for i := range f.Traces[ch].Codes8 {
			f.Traces[ch].Codes8[i] = code(i)
		}
	}
	h, s, fe := modelParts(tb, f)
	lv, ok := h.lv.(*board.Levels)
	if !ok {
		tb.Fatalf("the levels are %T", h.lv)
	}
	c := panel.New(s.Engine(), fe, lv, s.Hardware(), s.Tdivs(), 2e-6, tb.Logf)
	c.SetFrameSource(func(fn func(*sample.Frame)) { fn(asPublished(f)) })
	h.disp = c
	return h, c
}

// placeCursors turns p's time cursors on, at a and b from the trigger.
func placeCursors(tb testing.TB, p *panel.Controller, a, b string) {
	tb.Helper()
	p.SetCursorsOn(true)
	for row, at := range map[string]string{"curs.a": a, "curs.b": b} {
		if r := p.SheetSet(row, nil, at); !r.OK {
			tb.Fatalf("%s %s: %+v", row, at, r)
		}
	}
}

// dualParts is the handler over sc, fe and lv with the golden display and
// setup memory.
func dualParts(tb testing.TB, sc Scope, fe *analog.FrontEnd, lv *board.Levels) *Handler {
	tb.Helper()
	h := New(sc, fe, lv, nil, func() []byte { return []byte("BMPDATA") }, tb.Logf)
	h.disp = &goldenDisplay{on: [2]bool{true, true}}
	h.SetSetupMemory(&fakeSetupFiles{files: map[string]bool{}})
	return h
}

// The SDS1000CML+'s dialect answers every header the same over the
// instrument model alone as over its engine: the read-backs a controller
// sees do not change when the scope runs the core's cycle.
// TRLC-LINKS: REQ-SDS-024
func TestDialectOverTheModel(t *testing.T) {
	hm := modelHandler(t)
	raw, err := os.ReadFile("testdata/dialect.json")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	var diffs []string
	for i, l := range goldenLines {
		ge, ok := want[fmt.Sprintf("%03d", i)]
		if !ok {
			t.Fatalf("no recorded reply for command %d %q", i, l)
		}
		gm := hm.HandleLine([]byte(l + "\n"))
		if string(ge) == string(gm) {
			continue
		}
		diffs = append(diffs, fmt.Sprintf("%q: engine %q, model %q", l, ge, gm))
	}
	if len(diffs) > 0 {
		t.Fatalf("%d replies differ:\n%s", len(diffs), strings.Join(diffs, "\n"))
	}
}
