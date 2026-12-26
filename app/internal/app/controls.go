// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"sync"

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
	return o.FrontEnd.Set(ch, c)
}

// attach puts the front end's channels into model m, on or off as the front
// end has them, and keeps them there from now on.
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) attach(m *instrument.Model, levels *board.Levels) {
	a.mu.Lock()
	a.m, a.levels = m, levels
	for ch := range 2 {
		a.project(ch)
	}
	a.mu.Unlock()
	if levels != nil {
		levels.Reproject()
	}
}

// change runs set on the front end and puts channel ch's setting into the
// model, as one step to the owner's writes. Whether the channel is on is the
// model's to say (its triggers switch one on, REQ-DSO-300): the front end's
// copy follows it first, or this setting would put an old one back.
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) change(ch int, set func()) {
	a.mu.Lock()
	if on, ok := a.modelOn(ch); ok {
		a.SetOn(ch, on)
	}
	set()
	ok := a.project(ch)
	a.mu.Unlock()
	if ok && a.levels != nil {
		a.levels.Reproject()
	}
}

// Whole runs fn with no setting between the front end and the model: what fn
// reads of both belongs together (the page's scales and the settings its
// readings are of). fn sets nothing.
// TRLC-LINKS: REQ-SDS-015, REQ-SDS-164
func (a *modelAnalog) Whole(fn func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn()
}

// project puts channel ch's setting into the model and reports whether
// there is one; mu is held.
// TRLC-LINKS: REQ-SDS-015
func (a *modelAnalog) project(ch int) bool {
	if ch < 0 || ch > 1 || a.m == nil { // no model yet: attach projects them
		return false
	}
	c := a.Get(ch)
	_ = a.m.Change(func(s *instrument.State) error {
		if ch < len(s.Channels) {
			if was := hal.ProbeFactor(s.Channels[ch].Probe); hal.ProbeFactor(c.Probe) != was {
				s.ScaleZones(ch, hal.ProbeFactor(c.Probe)/was) // the zones are volts at the tip
			}
			s.Channels[ch] = c
		}
		return nil
	})
	return true
}

// modelOn is whether channel ch is on in the instrument model; ok is false
// without a model or for a channel it has not.
// TRLC-LINKS: REQ-SDS-015, REQ-SDS-293
func (a *modelAnalog) modelOn(ch int) (on, ok bool) {
	if a.m == nil {
		return false, false
	}
	a.m.View(func(s *instrument.State) {
		if ch >= 0 && ch < len(s.Channels) {
			on, ok = s.Channels[ch].On, true
		}
	})
	return on, ok
}

// ChannelOn reports whether channel ch is on: the instrument model's, which
// the engine samples by.
// TRLC-LINKS: REQ-SDS-015, REQ-SDS-293
func (a *modelAnalog) ChannelOn(ch int) bool {
	if on, ok := a.modelOn(ch); ok {
		return on
	}
	return a.Get(ch).On
}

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
