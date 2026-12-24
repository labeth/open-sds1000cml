// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"testing"

	"github.com/labeth/open-dso-core/hal/simboard"
	"github.com/labeth/open-dso-core/simdemo/demotest"
	scope "github.com/labeth/open-sds1000cml/app"
)

// This scope's application over a simulated board that rolls in the words
// this scope's roll stream has (acq: 8-bit codes with 8 fraction bits):
// the page draws what the LCD draws at every time/div, one channel and two.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-164
func TestTimebaseWalkBrowser(t *testing.T) {
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	sim, err := simboard.New(simboard.Config{
		Profile: prof, Roll: &simboard.Roll{Frac: 8},
		CodesPerDiv: 25, Depth: 20480, RecordDepth: 1 << 20, RecordScreens: 4, // as this scope's demo has them
	})
	if err != nil {
		t.Fatal(err)
	}
	demotest.Timebases(t, sim, deviceComposition(t).options())
}
