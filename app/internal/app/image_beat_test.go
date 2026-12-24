// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	"github.com/labeth/open-sds1000cml/app/internal/fpgaload"
)

// loadPort is the FPGA's configuration port as a reload finds it: it answers
// nSTATUS at once and CONF_DONE after late polls.
type loadPort struct {
	writes, late int
}

// TRLC-LINKS: REQ-SDS-005
func (p *loadPort) WriteCfg(uint16) error { p.writes++; return nil }

// TRLC-LINKS: REQ-SDS-005
func (p *loadPort) ReadCfg() (uint16, error) {
	if p.writes < 1000 { // before the shift: nSTATUS up
		return 0xffff, nil
	}
	if p.late--; p.late >= 0 {
		return 0, nil
	}
	return fpgaload.BitCONFDONE, nil
}

// The image loader the app gives its board beats the owner's heartbeat through
// the shift, not only before and after it: beside a bus search the shift alone
// outlasted the supervisor's patience.
// TRLC-LINKS: REQ-SDS-005, REQ-SDS-141
func TestAnImageShiftBeats(t *testing.T) {
	b := acq.New(acq.Config{})
	beats := 0
	b.SetBeat(func() { beats++ })
	o := imageSwitcher{fd: -1, beat: b.Beat}.options()
	o.AllowAnyLen, o.NConfigLow, o.PollEvery = true, time.Microsecond, time.Microsecond
	p := &loadPort{late: 5}
	const size = 188528 // the general image's
	if err := fpgaload.Reload(p, make([]byte, size), o); err != nil {
		t.Fatal(err)
	}
	if most := size/16384 + 5; beats < most {
		t.Errorf("%d beats in a shift of %d bytes and 5 polls, want %d", beats, size, most)
	}
}
