// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"testing"

	"github.com/labeth/open-dso-core/hal/simboard"
	"github.com/labeth/open-dso-core/scopeapp"
	"github.com/labeth/open-dso-core/simdemo/demotest"
	scope "github.com/labeth/open-sds1000cml/app"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
)

// This scope's application on one core as slow as its own: a web page open on
// it leaves the LCD its pictures.
// TRLC-LINKS: REQ-SDS-021, REQ-SDS-164
func TestPageLeavesTheLCDItsPictures(t *testing.T) {
	prof, err := scope.Profile(scope.Identity())
	if err != nil {
		t.Fatal(err)
	}
	demotest.PageShare(t, simboard.Config{
		Profile: prof, CodesPerDiv: 25, Depth: 20480, RecordDepth: 20480, RecordScreens: 4,
	}, func(t *testing.T) scopeapp.Options {
		t.Helper()
		c := deviceComposition(t)
		c.acq.Tuning().Defaults(acq.DefaultArmSettle, true, true) // as on the unit (wireBoard)
		return c.options()
	})
}
