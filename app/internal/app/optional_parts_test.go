// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/engine/fanout"
	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/scopeweb"
	"github.com/labeth/open-dso-core/streamview"
	"github.com/labeth/open-dso-core/uimodel"
	"github.com/labeth/open-dso-core/uimodel/panel"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	engine "github.com/labeth/open-sds1000cml/app/internal/scopeapi"
	"github.com/labeth/open-sds1000cml/app/internal/scpi"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// What SCPI and the web look for on the parts the app gives them, one line for
// each assertion of theirs. One that failed would only make its command do
// nothing on the scope, while their own tests' doubles have it.
type (
	scpiScopeParts interface {
		SetTrigType(int)
		SetSerialMode(int)
		SincePublish() time.Duration
		ForceTrigger()
		LeaseMoments(time.Duration) bool
		LeaseSamples(time.Duration)
	}
	webScopeParts interface {
		scpiScopeParts
		scopeweb.FrameHolder
		WaitNextFrame(uint64, time.Duration) uint64
		SetRollStream(bool)
		SetPrecisionRate(float64) float64
		EndWebDecodedCapture(context.Context) (bool, error)
		SerialConfig() engine.SerialParams
		LeaseRawTurn(time.Duration)
		LeaseSpectrumView(time.Duration)
		LeaseSampleView(time.Duration)
		LeaseSearchView(time.Duration)
		LeaseBusSamples(float64, time.Duration)
		LeaseViewWindow(engine.ViewSurface, float64, float64, int, time.Duration)
		AskView() bool
		LeaseMoments(time.Duration) bool
	}
	frontParts interface {
		ProbeFactor(int) float64
		Coupling(int) int
		SetBWL(int, bool) error
		BWL(int) bool
		Ladder(int) []hal.Step
		ChannelOn(int) bool
		SetChannelOn(int, bool)
		UserCal() *analog.UserCal
	}
	panelParts interface {
		InjectButtonWait(string, time.Duration) bool
		CursorReadout(int) uimodel.CursorReadout
		CursorsOn() bool
		SetCursorsOn(bool)
		AddMeas(string, int) bool
		TraceOn(int) bool
		SetTraceOn(int, bool)
		ClearMask()
		SuperresStatus() (active, review bool, bits float64, frames, rejected int, status string)
		StreamStatus() (streamview.View, bool)
		PanelStatus() panel.Status
		SoundHeld() string
		RepeatCaption() (string, bool)
		SoundRemoteLease(string, func()) bool
		SoundSettings() panel.SoundSettings
		SetSoundSettings(panel.SoundSettings) panel.SoundSettings
		SoundAction(string) error
		SoundReport(api, marks bool) panel.SoundReport
		SoundWant(api, marks bool)
	}
	boardParts interface {
		SetExtensions([]hal.Extension)
		SetPanelScan(sramcapture.PanelConfig) error
		PanelScan() (sramcapture.PanelFrame, error)
	}

	// engineParts is what the adapters forward: the running engine must have
	// each, as a forward to one without it does nothing.
	engineParts interface {
		SincePublish() time.Duration
		ForceTrigger()
		SetZones([]engine.Zone)
		Zones() []engine.Zone
		SetZoneMode(int)
		SetSerialParams(engine.SerialParams)
		SetSerialMode(int)
		SerialConfig() engine.SerialParams
		SetBodeMode(bool, int, int)
		ClearBode()
		BodePoints() []engine.BodePoint
		SetRollStream(bool)
		SetPrecisionRate(float64) float64
		EndWebDecodedCapture(context.Context) (bool, error)
		LeaseRawTurn(string, time.Duration)
		LeaseSpectrumView(time.Duration)
		LeaseSampleView(time.Duration)
		LeaseSearchView(time.Duration)
		LeaseBusSamples(float64, time.Duration)
		LeaseViewWindow(engine.ViewSurface, float64, float64, int, time.Duration)
		AskView(surface int)
		LeaseMoments(time.Duration) bool
		LeaseSamplesFor(string, time.Duration)
	}
)

var (
	_ scpiScopeParts  = scopeSource{}
	_ webScopeParts   = (*webEngine)(nil)
	_ frontParts      = (*modelAnalog)(nil)
	_ panelParts      = (*panel.Controller)(nil)
	_ boardParts      = (*acq.Board)(nil)
	_ scpi.SetupFiles = (*panel.SharedSetups)(nil)
)

// The engine the app runs has every part the adapters forward to.
// TRLC-LINKS: REQ-SDS-024, REQ-SDS-162
func TestTheEngineHasWhatTheAdaptersForward(t *testing.T) {
	if e := modelRig(t).ctl; !isA[engineParts](e) {
		t.Errorf("%T lacks a part that SCPI or the web reaches through it", e)
	}
}

// TRLC-LINKS: REQ-SDS-024
func isA[T any](v any) bool { _, ok := v.(T); return ok }

// TRSE EDGE over a pulse and over a serial trigger sets the edge trigger, on
// the engine the app gives SCPI.
// TRLC-LINKS: REQ-SDS-024
func TestTRSEEdgeOverTheAppsEngine(t *testing.T) {
	r := modelRig(t)
	src := scopeSource{r.ctl, fanout.NewFrames()}
	h := scpi.New(src, r.afe, r.levels, r.pc, nil, t.Logf)
	for name, set := range map[string]func(){
		"pulse":  func() { src.SetTrigType(1) },
		"slope":  func() { src.SetTrigType(2) },
		"serial": func() { src.SetSerialMode(engine.SerialTrigger) },
	} {
		set()
		if st := src.Snapshot(); st.TrigType == 0 && st.SerialMode == 0 {
			t.Fatalf("%s: the trigger was not set", name)
		}
		got := string(h.HandleLine([]byte("TRSE EDGE,SR,C1,HT,OFF;TRSE?")))
		if st := src.Snapshot(); got != "TRSE EDGE,SR,C1,HT,OFF\n" || st.TrigType != 0 || st.SerialMode != 0 {
			t.Errorf("over a %s trigger: %q, type %d, serial %d", name, got, st.TrigType, st.SerialMode)
		}
	}
}
