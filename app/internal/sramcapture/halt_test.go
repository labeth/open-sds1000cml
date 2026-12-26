// ENGMODEL-OWNER-UNIT: FU-APP-SRAMCAPTURE

package sramcapture

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// primingBus is a fabric between an arm's command and the record's start: it
// acknowledges a halt there and starts the record all the same, primes status
// reads later (below zero: never).
type primingBus struct {
	*fakeBus
	primes int
	halts  int
}

func (p *primingBus) Read(plane uint8, s uint16) (uint16, error) {
	if s == 1 && p.primes > 0 {
		if p.primes--; p.primes == 0 {
			p.flags |= 8 // the record runs
		}
	}
	return p.fakeBus.Read(plane, s)
}

func (p *primingBus) RawWrite(s, v uint16) error {
	if s == 1 && v == 5 {
		p.halts++
		if p.primes != 0 {
			p.flags ^= 512 // acknowledged, and nothing else
			return nil
		}
	}
	return p.fakeBus.RawWrite(s, v)
}

// priming is a capture whose arm's command was just given.
func priming(t *testing.T, primes int) (*Capture, *primingBus) {
	t.Helper()
	f := frozenBus()
	c := client(t, f)
	f.flags = 64
	p := &primingBus{fakeBus: f, primes: primes}
	c.bus = p
	return c, p
}

// A halt that meets the start of the record is given again, and the next arm is
// taken.
// TRLC-LINKS: REQ-SDS-082
func TestAHaltAtTheRecordsStartHalts(t *testing.T) {
	for _, primes := range []int{3, 5, 200} {
		c, p := priming(t, primes)
		said := 0
		c.SetLog(func(string, ...any) { said++ })
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := c.Halt(ctx)
		cancel()
		if err != nil || p.halts != 2 || said != 1 {
			t.Fatalf("a record that starts %d looks after its halt: %v after %d halts, %d lines", primes, err, p.halts, said)
		}
		if err := c.Arm(context.Background(), Config{PreWords: 1, PostWords: 1, Normal: true}); err != nil {
			t.Fatalf("the arm after it: %v", err)
		}
	}
}

// A halt whose time passed while another caller had the bus is given all the
// same; one its caller took back is not.
// TRLC-LINKS: REQ-SDS-082
func TestALateHaltIsGiven(t *testing.T) {
	f := frozenBus()
	c := client(t, f)
	f.flags = 64 | 8
	late, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := c.Halt(late); err != nil || f.flags&8 != 0 {
		t.Fatalf("a halt past its deadline: %v, status %04x", err, f.flags)
	}
	f.flags = 64 | 8
	n := f.writes
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Halt(gone); !errors.Is(err, context.Canceled) || f.writes != n {
		t.Fatalf("a halt taken back: %v, %d writes", err, f.writes-n)
	}
}

// A fabric that never gets ready ends the halt at its deadline, and Arm says why
// it refuses.
// TRLC-LINKS: REQ-SDS-082
func TestAFabricThatDoesNotHalt(t *testing.T) {
	c, _ := priming(t, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := c.Halt(ctx); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "waits for samples") {
		t.Fatalf("halt: %v", err)
	}
	if err := c.Arm(context.Background(), Config{PreWords: 1, PostWords: 1}); !errors.Is(err, ErrRuns) {
		t.Fatalf("arm: %v", err)
	}
}
