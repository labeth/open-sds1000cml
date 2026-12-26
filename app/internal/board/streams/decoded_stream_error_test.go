// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package streams

import (
	"strings"
	"testing"

	"github.com/labeth/open-dso-core/decodedlines"
	core "github.com/labeth/open-dso-core/engine"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// Every protocol that streams through the FPGA's decoded events and whose
// receiver reports errors stops "on error" in hardware: its stream's capture carries the decoder and a
// sequence whose one element is the error token, so the first error the
// decoder publishes once the record's history is in fires the trigger.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestDecodedStreamOnErrorPlansTheErrorToken(t *testing.T) {
	images := map[string]*DecodedStreams{}
	for name, c := range map[string]acq.Caps{
		"general": {UART: true, I2C: true, SPI: true, Sequence: true},
		"packet": {
			SENT: true, MIL1553: true, Sequence: true, SequenceOnly: true,
			Packet: 1<<core.SerCAN | 1<<core.SerARINC | 1<<core.SerFlexRay,
		},
		"line": {Manchester: true, USBLS: true, Sequence: true, SequenceOnly: true},
	} {
		e := testStreams(nil, nil)
		e.h.board().SetImageCaps(c)
		images[name] = e
	}
	for _, c := range []struct {
		image string
		p     SerialParams
	}{
		{"general", SerialParams{Proto: core.SerUART, Baud: 115200, Bits: 8, Parity: "none"}},
		{"general", SerialParams{Proto: core.SerMIDI, Baud: 31250}},
		{"general", SerialParams{Proto: core.SerSPI, ChA: 0, ChB: 1, SPIClockHz: 1000000}},
		{"packet", SerialParams{Proto: core.SerCAN, Baud: 500000}},
		{"packet", SerialParams{Proto: core.SerARINC, Baud: 100000, ARINCCodes: 0x8d72a15c}},
		{"packet", SerialParams{Proto: core.SerFlexRay, Baud: 10000000}},
		{"packet", SerialParams{Proto: core.SerMIL1553, Baud: 1000000}},
		{"packet", SerialParams{Proto: core.SerSENT, TickNs: 3000, Nibbles: 6}},
		{"line", SerialParams{Proto: core.SerManchester, Baud: 1000000, Bits: 16}},
		{"line", SerialParams{Proto: core.SerUSB, Baud: 12000000}},
	} {
		e := images[c.image]
		p := c.p
		p.Threshold, p.HaveThr, p.ThresholdB, p.HaveThrB = 128, true, 128, true
		p.Addr, p.RW = -1, 2
		p.Pattern = []PatternElem{{Kind: core.PatternError}}
		cfg, err := e.decodedStreamConfig(p, StreamOnError)
		if err != nil {
			t.Errorf("protocol %d on the %s image: %v", c.p.Proto, c.image, err)
			continue
		}
		if uint64(cfg.PreWords)*2 != decodedlines.HistorySamples {
			t.Errorf("protocol %d: a history of %d words, the transcript's window %d samples", c.p.Proto, cfg.PreWords, decodedlines.HistorySamples)
		}
		if cfg.Sequence.Length != 1 || cfg.Sequence.Elements[0].Kind != sramcapture.SequenceError || cfg.Sequence.Qualify || !cfg.Normal {
			t.Errorf("protocol %d (%s): sequence %+v", c.p.Proto, acq.HardwareSerialName(&cfg), cfg.Sequence)
		}
	}
}

// I2C's receiver reports no errors: a stream to stop on one is refused in
// words, not started to run for ever.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestI2CStreamOnErrorIsRefused(t *testing.T) {
	_, err := testStreams(nil, nil).BeginDecodedStream(t.Context(), SerialParams{Proto: core.SerI2C, ChB: 1}, StreamOnError, 0)
	if err == nil || !strings.Contains(err.Error(), "reports no errors") {
		t.Fatalf("a stream to stop on an I2C error: %v", err)
	}
}

// An ARINC 429 stream is planned on the scope's own board host, on the slicer
// levels it brings from the decode it starts from, or on the ones the bus
// trigger learned; with neither it is not planned.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-018
func TestARINCStreamPlansOnTheRealHost(t *testing.T) {
	const brought, learned = 0x8d72a15c, 0x9070a55a
	plan := func(codes uint32, note uint32) (sramcapture.Config, error) {
		e := testStreams(nil, nil)
		if _, ok := e.h.(*boardHost); !ok {
			t.Fatalf("the streams' host is a %T, not the scope's", e.h)
		}
		e.h.board().SetImageCaps(acq.Caps{Sequence: true, SequenceOnly: true, Packet: 1 << core.SerARINC})
		if note != 0 {
			e.h.board().NoteARINCAux(note)
		}
		return e.decodedStreamConfig(SerialParams{
			Proto: core.SerARINC, Baud: 100000, Threshold: 128, HaveThr: true, Addr: -1, RW: 2, ARINCCodes: codes,
			Pattern: []PatternElem{{Kind: core.PatternError}},
		}, StreamManual)
	}
	for _, c := range []struct {
		name               string
		codes, noted, want uint32
	}{{"brought", brought, 0, brought}, {"brought over older ones", brought, learned, brought}, {"learned by the trigger", 0, learned, learned}} {
		cfg, err := plan(c.codes, c.noted)
		if err != nil || !cfg.Packet.Enabled || cfg.Packet.Aux != c.want {
			t.Errorf("%s: %v, packet block %+v, want levels %#x", c.name, err, cfg.Packet, c.want)
		}
	}
	if cfg, err := plan(0, 0); err == nil {
		t.Errorf("planned without levels: %+v", cfg.Packet)
	}
}
