// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"errors"
	"testing"

	"github.com/labeth/open-dso-core/hal"
)

// brokenPanel is a panel plane whose writes of one register fail.
type brokenPanel struct {
	cs3Log
	fails uint16 // 0: none
}

func (p *brokenPanel) Write(plane uint8, sel, val uint16) error {
	if p.fails != 0 && sel == p.fails {
		return errors.New("bus: input/output error")
	}
	return p.cs3Log.Write(plane, sel, val)
}

// An offset, level or lamp write that fails is written at the next flush, its
// newest code; what was written is not written again.
// TRLC-LINKS: REQ-SDS-001
func TestAFailedPanelWriteIsWrittenAgain(t *testing.T) {
	for _, reg := range []uint16{cs3OffC1Lo, cs3OffC1Hi, cs3OffC2Lo, cs3OffC2Hi, cs3LevelALo, cs3LevelBHi, cs3LEDHi} {
		p, heard := &brokenPanel{fails: reg}, 0
		b := New(Config{Panel: p, WriteErr: func(error) { heard++ }})
		b.StageOffsetDAC(0, 0x1234)
		b.StageOffsetDAC(1, 0x2345)
		b.StageLevelDAC(0x3456)
		b.StageLamps(0x0102)
		b.Platform().Service()
		if heard == 0 {
			t.Fatalf("%#x: the failure was not heard", reg)
		}
		b.StageOffsetDAC(1, 0x2399)
		p.fails, p.writes = 0, nil
		b.Platform().Service()
		got := map[uint16]uint16{}
		for _, w := range p.writes {
			got[w[0]] = w[1]
		}
		want := map[uint16]uint16{cs3OffC2Lo: 0x99, cs3OffC2Hi: 0x23} // staged since
		switch reg {
		case cs3OffC1Lo, cs3OffC1Hi:
			want[cs3OffC1Lo], want[cs3OffC1Hi] = 0x34, 0x12
		case cs3LevelALo, cs3LevelBHi:
			want[cs3LevelALo], want[cs3LevelAHi], want[cs3LevelBLo], want[cs3LevelBHi] = 0x56, 0x34, 0x56, 0x34
		case cs3LEDHi:
			want[cs3LEDStrobe], want[cs3LEDHi], want[cs3LEDLo] = 1, 1, 2
		}
		if len(got) != len(want) {
			t.Errorf("%#x failed: then %v, want %v", reg, got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%#x failed: then %#x at %#x, want %#x", reg, got[k], k, v)
			}
		}
		p.writes = nil
		if b.Platform().Service(); len(p.writes) != 0 {
			t.Errorf("%#x failed: written once more, %v", reg, p.writes)
		}
	}
}

// refusingFE refuses a setting on C1.
type refusingFE struct {
	hal.FrontEnd
	ch [2]hal.Channel
}

func (f *refusingFE) Get(ch int) hal.Channel                            { return f.ch[ch] }
func (f *refusingFE) Preview(_ int, c hal.Channel) (hal.Channel, error) { return c, nil }

func (f *refusingFE) Set(ch int, c hal.Channel) (hal.Channel, error) {
	if ch == 0 {
		return f.ch[0], errors.New("refused")
	}
	f.ch[ch] = c
	return c, nil
}

// A setting of C1 the front end refuses does not leave C2's behind.
// TRLC-LINKS: REQ-SDS-015
func TestOneChannelsRefusalLeavesTheOther(t *testing.T) {
	fe := &refusingFE{ch: [2]hal.Channel{{VoltsDiv: 1}, {VoltsDiv: 1}}}
	f := newFrontEndFacet(fe)
	for ch := range 2 {
		if _, err := f.Set(ch, hal.Channel{VoltsDiv: 2}); err != nil {
			t.Fatal(err)
		}
	}
	if applied, err := f.write(); !applied || err == nil {
		t.Errorf("applied %v, %v", applied, err)
	}
	if fe.ch[1].VoltsDiv != 2 || f.pendingWrite() {
		t.Errorf("C2 at %g V/div, still pending %v", fe.ch[1].VoltsDiv, f.pendingWrite())
	}
}
