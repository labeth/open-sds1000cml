// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import "testing"

// The scope names itself in the setups it saves: one of another scope is known
// for one, and its trigger word and depth are not taken.
// TRLC-LINKS: REQ-SDS-167
func TestTheScopeNamesItselfInItsSetups(t *testing.T) {
	if n := deviceComposition(t).options().Name; n != "open-sds1000cml" {
		t.Errorf("a setup names %q", n)
	}
}
