// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package sramcapture

import (
	"errors"
	"testing"
)

// failingBus is tripBus that keeps the table words written and refuses one
// of them.
type failingBus struct {
	tripBus
	fail  bool
	table int
}

func (b *failingBus) RawWrite(s, _ uint16) error {
	if b.fail && s == 100 {
		b.fail = false
		return errors.New("the bus did not answer")
	}
	if s == 100 {
		b.table++
	}
	return nil
}

func (b *failingBus) Read(p uint8, s uint16) (uint16, error) {
	if s == symbolLoaded {
		return 1, nil // the table of the trigger before
	}
	return b.tripBus.Read(p, s)
}

// A symbol table whose writes fail on the way to the FPGA is not remembered as
// loaded: the next arm writes it again.
// TRLC-LINKS: REQ-SDS-013
func TestASymbolTableNotWrittenIsWrittenAgain(t *testing.T) {
	b := &failingBus{}
	c := &Capture{bus: b}
	cfg := SymbolTriggerConfig{Enabled: true, Mode: 1, LeadLen: 4, Prescale: 1, UnitQ8: 256}
	arm := func() error { // as Arm queues its writes
		c.queueWrites = true
		err := c.configureSymbol(10, cfg)
		c.queueWrites = false
		return errors.Join(err, c.flushWrites())
	}
	if err := arm(); err != nil || b.table != len(cfg.Table) {
		t.Fatalf("%d table words written, %v", b.table, err)
	}
	cfg.Table[3], b.fail = 7, true
	if arm() == nil {
		t.Fatal("the failed write went unseen")
	}
	b.table = 0
	if err := arm(); err != nil || b.table != len(cfg.Table) {
		t.Errorf("the next arm wrote %d of the table's %d words, %v", b.table, len(cfg.Table), err)
	}
}
