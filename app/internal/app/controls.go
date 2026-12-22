// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"sync"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-sds1000-board/analog"
	"github.com/labeth/open-sds1000cml/app/internal/board"
)

// modelAnalog is the analog front end as the controllers drive it: its
// setters are the front end's (its shadows answer at once, its relays and
// gains are written on the owner with nothing armed), and each writes the
// channel's setting, as the front end applies it, into the instrument
// model, with the trigger level's volts on the new range. The model is
// attached once the core's application built it (composition.attach).
type modelAnalog struct {
	*analog.FrontEnd
	m      *instrument.Model
	levels *board.Levels

	// mu makes a setting's change in the front end and in the model one
	// step to the owner's writes (ownerAnalog).
	mu sync.Mutex
}

// ownerAnalog is the front end as the board's staging writes it (OWNER).
// The engine takes the wanted state, halts the capture, stages the state
// and writes it at the next arm; a knob turned meanwhile has set the front
// end already, and the older setting written over it would undo the click
// and give the next one the wrong place to step from. A channel's newest
// wanted setting is written instead.
type ownerAnalog struct {
	*analog.FrontEnd
	a *modelAnalog

	stale int       // older settings not written, for the log
	last  time.Time // the last of them logged
}

// Set applies channel ch's wanted setting, c when there is no model or the
// front end refuses the wanted one (hal.FrontEnd).
// TRLC-LINKS: REQ-SDS-015
func (o *ownerAnalog) Set(ch int, c hal.Channel) (hal.Channel, error) {
	o.a.mu.Lock()
	defer o.a.mu.Unlock()
	if o.a.m == nil {
		return o.FrontEnd.Set(ch, c)
	}
	was := c
	o.a.m.View(func(s *instrument.State) {
		if ch >= 0 && ch < len(s.Channels) {
			c = s.Channels[ch]
		}
	})
	if _, err := o.Preview(ch, c); err != nil {
		c = was
	}
	if c != was {
		o.stale++
		if now := time.Now(); now.Sub(o.last) >= time.Second {
			o.last = now
			logf("front end: C%d changed during a commit, %g V/div kept over %g (%d so far)", ch+1, c.VoltsDiv, was.VoltsDiv, o.stale)
		}
	}
	return o.FrontEnd.Set(ch, c)
}

// change runs set on the front end and puts channel ch's setting into the
// model, as one step to the owner's writes.
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) change(ch int, set func()) {
	a.mu.Lock()
	set()
	ok := a.project(ch)
	a.mu.Unlock()
	if ok && a.levels != nil {
		a.levels.Reproject()
	}
}

// project puts channel ch's setting into the model and reports whether
// there is one; mu is held.
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) project(ch int) bool {
	if ch < 0 || ch > 1 || a.m == nil { // no model yet: attach projects both
		return false
	}
	c := a.Get(ch)
	_ = a.m.Change(func(s *instrument.State) error {
		if ch < len(s.Channels) {
			s.Channels[ch] = c
		}
		return nil
	})
	return true
}

// ChannelOn reports whether channel ch is on (the front end keeps it, as
// the instrument model has it).
// TRLC-LINKS: REQ-SDS-015, REQ-SDS-293
func (a *modelAnalog) ChannelOn(ch int) bool { return a.Get(ch).On }

// SetChannelOn switches channel ch on or off and writes it into the
// instrument model: the engine's request then names only the channels on,
// which the one-channel mode plans on; both are always recorded.
// TRLC-LINKS: REQ-SDS-015, REQ-SDS-293
func (a *modelAnalog) SetChannelOn(ch int, on bool) {
	a.change(ch, func() { a.SetOn(ch, on) })
}

// Set applies c to channel ch (hal.FrontEnd).
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) Set(ch int, c hal.Channel) (got hal.Channel, err error) {
	a.change(ch, func() { got, err = a.FrontEnd.Set(ch, c) })
	return got, err
}

// SetVdiv sets channel ch's detent.
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) SetVdiv(ch, idx int) (err error) {
	a.change(ch, func() { err = a.FrontEnd.SetVdiv(ch, idx) })
	return err
}

// SetVdivV sets channel ch's V/div at the BNC.
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) SetVdivV(ch int, v float64) (err error) {
	a.change(ch, func() { err = a.FrontEnd.SetVdivV(ch, v) })
	return err
}

// SetProbe sets channel ch's probe factor.
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) SetProbe(ch int, x float64) {
	a.change(ch, func() { a.FrontEnd.SetProbe(ch, x) })
}

// SetCoupling sets channel ch's coupling.
// TRLC-LINKS: REQ-SDS-096
func (a *modelAnalog) SetCoupling(ch, mode int) (err error) {
	a.change(ch, func() { err = a.FrontEnd.SetCoupling(ch, mode) })
	return err
}

// SetBWL sets channel ch's bandwidth limit.
// TRLC-LINKS: REQ-SDS-097
func (a *modelAnalog) SetBWL(ch int, on bool) (err error) {
	a.change(ch, func() { err = a.FrontEnd.SetBWL(ch, on) })
	return err
}

// SetOffset stages channel ch's offset at the BNC and returns its DAC code.
// TRLC-LINKS: REQ-SDS-095
func (a *modelAnalog) SetOffset(ch int, volts float64) (code uint16) {
	a.change(ch, func() { code = a.FrontEnd.SetOffset(ch, volts) })
	return code
}

// SetOffsetV stages channel ch's offset at the BNC.
// TRLC-LINKS: REQ-SDS-095
func (a *modelAnalog) SetOffsetV(ch int, volts float64) {
	a.change(ch, func() { a.FrontEnd.SetOffsetV(ch, volts) })
}

// OffsetSet reports that channel ch's offset was set (its DAC code is
// staged), for the settings file.
// TRLC-LINKS: REQ-SDS-095, REQ-SDS-089
func (a *modelAnalog) OffsetSet(ch int) bool { return a.levels != nil && a.levels.OffsetSet(ch) }
