// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"testing"
	"time"

	"github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-dso-core/scopeweb"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
)

// cycleSound is the audio stream of the core's cycle, which runs beside the
// engine the application gives the web scope.
type cycleSound struct{}

func (cycleSound) LeaseSound(time.Duration)    {}
func (cycleSound) SoundInfo() engine.SoundInfo { return engine.SoundInfo{} }
func (cycleSound) SoundRead(uint64, int, []uint16, []uint16) engine.SoundBlock {
	return engine.SoundBlock{}
}
func (cycleSound) SoundWait(uint64, time.Duration) uint64 { return 0 }

// TestSoundBesideTheEngine: the web offers SOUND on a scope whose engine has
// no audio stream of its own but whose cycle streams (WithParts), as the
// instrument does; without the stream it says why not. The page of the real
// scope had no SOUND, with a reason that was not one.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-274
func TestSoundBesideTheEngine(t *testing.T) {
	b := acq.New(acq.Config{})
	b.SetFrontEnd(analog.New(remoteSPI{}, func(time.Duration) {}, nil))
	sound := func(p scopeweb.Parts) (bool, string) {
		s := New(&fakeScope{frame: goldenNative(31)}, nil, nil, nil, nil, WithBoard(b), WithParts(p))
		f := s.CapsDocument().Features["sound"]
		return f.OK, f.Why
	}
	if ok, why := sound(scopeweb.Parts{Sound: cycleSound{}}); !ok {
		t.Errorf("SOUND is not offered though the cycle streams: %s", why)
	}
	if ok, why := sound(scopeweb.Parts{}); ok || why == "" {
		t.Errorf("without a stream: offered %v, reason %q", ok, why)
	}
}
