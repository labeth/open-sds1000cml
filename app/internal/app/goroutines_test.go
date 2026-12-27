// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"testing"

	"github.com/labeth/open-dso-core/faults/scan"
)

// No goroutine of the application starts past the core's package faults: a panic
// in it would end the scope's program.
// TRLC-LINKS: REQ-SDS-001
func TestEveryGoroutineOfTheAppIsKept(t *testing.T) {
	bare, err := scan.Bare("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range bare {
		t.Errorf("%s: start it with a faults.Keeper", at)
	}
}
