// ENGMODEL-OWNER-UNIT: FU-APP-BUS

package bus

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// drumFake is a stream image whose drum always has a full bank ready: banks of
// 2560 words numbered in turn, at the decimation's log.
type drumFake struct {
	workerFake
	log     uint16
	backlog bool
	next    uint64 // the ready bank's first word
	banks   int    // left to give
	index   uint16
}

// TRLC-LINKS: REQ-SDS-035
func (f *drumFake) Read(plane uint8, sel uint16) (uint16, error) {
	bank := uint16(f.next / 2560 & 1)
	switch {
	case sel == 13:
		return 11, nil
	case sel == 26:
		return 5120, nil
	case sel == 27:
		return f.index, nil
	case sel == 28:
		return f.log, nil
	case sel == 32:
		v := uint16(256)
		if f.banks > 0 {
			v |= 1 << bank
		}
		if f.backlog {
			v |= 8192
		}
		return v, nil
	case sel == 33 || sel == 34:
		return 1280, nil
	case sel >= 35 && sel < 43:
		if (sel-35)/4 != bank {
			return 0xffff, nil
		}
		return uint16(f.next >> (16 * ((sel - 35) % 4))), nil
	case sel >= 65 && sel <= 68 || sel == 61 || sel == 17:
		return 0, nil
	}
	return f.workerFake.Read(plane, sel)
}

// TRLC-LINKS: REQ-SDS-035
func (f *drumFake) RawWrite(sel, value uint16) error {
	switch sel {
	case 17:
		f.index = (value + 5120) % 10240
	case 20:
		f.next += 2560
		f.banks--
	}
	return nil
}

// A drum that reads on past a burst's end numbers its wrong words like good
// ones: once more came out than the stream can have made, the stream ends with a
// fault that counts them, and those not read yet are not given out. A backlog of
// words that were made, and a stream without one, go on.
// TRLC-LINKS: REQ-SDS-035
func TestAStreamGivesNoMoreWordsThanWereMade(t *testing.T) {
	start := func(log uint16) (*drumFake, *acquisitionWorker) {
		f := &drumFake{log: log}
		c, err := sramcapture.New(f)
		if err != nil {
			t.Fatal(err)
		}
		w := &acquisitionWorker{bus: f, capture: c, sOn: true, sShared: true, sring: make([]byte, 1<<20)}
		f.banks = 1
		w.streamPump()
		if w.sFault != nil || w.sExpected != 2560 || w.sSureAt.IsZero() {
			t.Fatalf("the first bank: %d words, fault %v", w.sExpected, w.sFault)
		}
		return f, w
	}
	look := func(w *acquisitionWorker) { w.sLastPump = time.Time{}; w.streamPump() }

	f, w := start(20) // 477 words a second
	f.banks, f.backlog = 6, true
	look(w)
	if w.sFault != nil || w.sExpected != 7*2560 {
		t.Fatalf("a backlog the fabric can hold: %d words, fault %v", w.sExpected, w.sFault)
	}
	var reply [16]byte
	if _, err := w.streamPeek(0, reply[:]); err != nil {
		t.Fatal(err)
	}
	f.banks = 8
	look(w)
	if !errors.Is(w.sFault, errStreamExcess) || w.sExpected != 8*2560 {
		t.Fatalf("more words than were made: %d words, fault %v", w.sExpected, w.sFault)
	}
	if got := w.sCount / 4; got != 7*2560 {
		t.Errorf("%d words left to read, want the %d shown before the fault", got, 7*2560)
	}
	if _, err := w.streamPeek(uint32(7*2560*4), reply[:]); !errors.Is(err, errStreamExcess) {
		t.Errorf("after them: %v (%d bytes), want the fault", err, binary.LittleEndian.Uint32(reply[12:]))
	}

	f, w = start(20)
	f.banks = 8
	look(w)
	f.banks = 8
	look(w)
	if w.sFault != nil || w.sExpected != 17*2560 {
		t.Errorf("without a backlog: %d words, fault %v", w.sExpected, w.sFault)
	}

	f, w = start(8) // 1.95 million words a second
	w.sSureAt = w.sSureAt.Add(-time.Second)
	f.backlog = true
	for range 10 {
		f.banks = 8
		look(w)
	}
	if w.sFault != nil || w.sExpected != 81*2560 {
		t.Errorf("a second's words drained late: %d words, fault %v", w.sExpected, w.sFault)
	}
}
