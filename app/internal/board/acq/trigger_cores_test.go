// ENGMODEL-OWNER-UNIT: FU-APP-ENGINE

package acq

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

// comparator is the fabric's edge comparator (sram_edge_pair) on the raw codes
// raw(i): the samples it fires at with configuration c. A decimated capture's
// fires once five samples on end are past the level.
func comparator(c *sramcapture.Config, n int, raw func(i int) uint8) (fires []int) {
	run, streak, armed := 1, 0, false
	if c.DecimationLog2 != 0 {
		run = 5
	}
	level, band := int(c.TriggerLevel), int(c.TriggerHysteresis)
	low, high := max(level-band, 0), min(level+band, 255)
	for i := range n {
		x := int(raw(i))
		past, far := x >= level, x <= low
		if c.Falling {
			past, far = x <= level, x >= high
		}
		if !past {
			streak, armed = 0, armed || far
			continue
		}
		if streak++; streak == run && armed {
			fires, armed = append(fires, i), false
		}
	}
	return fires
}

// coredBoard is a board whose converter cores stand apart, and the raw code a
// core reads code v on channel ch as.
func coredBoard(t *testing.T, fe hal.FrontEnd, decim int) (*Board, func(ch, i int, v float64) uint8) {
	t.Helper()
	b, _, _ := newTestBoard()
	b.SetFrontEnd(fe)
	cal := &InterleaveCalibration{Vdiv: [2]float64{1, 1}}
	n := len(cal.Offset[0])
	for ch, off := range [2][5]float64{{-4.5, 6.5, -4.4, 5.4, -3}, {.8, -2.6, 1.2, .7, -.1}} {
		for k := range n {
			cal.Offset[ch][k] = off[k]
		}
	}
	cal.slope[0][0], cal.slope[0][1] = -.01, .01
	b.SetInterleaveCalibration(cal)
	if err := b.Acquirer().Configure(hal.Plan{Request: hal.Request{PretrigFrac: .5}, SampleS: float64(decim) * 2e-9, Depth: int(sramcapture.Words), AcqDecim: decim}); err != nil {
		t.Fatal(err)
	}
	return b, func(ch, i int, v float64) uint8 {
		k := i % n
		return uint8(math.Round(min(max(v+cal.Offset[ch][k]+cal.slope[ch][k]*(v-128), 0), 255)))
	}
}

func levelSpec(ch int, slope hal.Slope, v float64) hal.TriggerSpec {
	return hal.TriggerSpec{Stages: []hal.TrigStage{{Node: hal.NodeEdge, Source: hal.Source{Kind: hal.Analog, Index: ch}, Levels: hal.Levels{High: v, Slope: slope}}}}
}

var levelRanges = []float64{.05, .1, .2, .5, 1, 2, 5}

// The edge trigger fires where the signal passes the level that was set, as the
// record shows it, at every V/div, on both channels and slopes, decimated or
// not: the comparator reads the converters' own codes, whose cores stand up to 11
// codes apart, and fired a quarter of a division away from the level.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func TestTheEdgeFiresAtTheLevelSet(t *testing.T) {
	for _, vdiv := range levelRanges {
		for _, decim := range []int{1, 16} {
			b, raw := coredBoard(t, offsetFrontEnd{vdiv: [2]float64{vdiv, vdiv}, off: [2]float64{0, vdiv}}, decim)
			for ch := range 2 {
				for _, slope := range []hal.Slope{hal.Rising, hal.Falling} {
					for _, div := range []float64{-2, -.3, 0, .4, 1, 2.5} {
						if err := b.Trigger().Program(levelSpec(ch, slope, div*vdiv)); err != nil {
							t.Fatal(err)
						}
						at := b.levelScale(ch).Word(div * vdiv)
						ramp := func(i int) float64 { // 40 codes through the level, a code in 100 samples
							v := float64(i)/100 - 20
							if slope == hal.Falling {
								v = -v
							}
							return at + v
						}
						c := b.Staged()
						f := comparator(&c, 4000, func(i int) uint8 { return raw(ch, i, ramp(i)) })
						if len(f) != 1 || math.Abs(ramp(f[0])-at) > 1.1 {
							got := math.NaN()
							if len(f) > 0 {
								got = (ramp(f[0]) - at) / CodesPerDiv
							}
							t.Errorf("%g V/div, decimated by %d, C%d %v, level %g div: %d fires, the first %.2f div from the level", vdiv, decim, ch+1, slope, div, len(f), got)
						}
					}
				}
			}
		}
	}
}

// The cores' offsets are learned from the records: a level set before they were known
// goes to the comparator with them at the next arm, on a DC-coupled channel too, with
// nothing set in between, and an arm without news plans nothing.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func TestALevelFollowsTheOffsetsLearned(t *testing.T) {
	b, m, _ := newTestBoard()
	b.SetFrontEnd(offsetFrontEnd{vdiv: [2]float64{1, 1}})
	cal := &InterleaveCalibration{Vdiv: [2]float64{1, 1}}
	b.SetInterleaveCalibration(cal)
	if err := b.Acquirer().Configure(hal.Plan{Request: hal.Request{PretrigFrac: .5}, SampleS: 2e-9, Depth: int(sramcapture.Words), AcqDecim: 1}); err != nil {
		t.Fatal(err)
	}
	if err := b.Trigger().Program(levelSpec(0, hal.Rising, 1)); err != nil {
		t.Fatal(err)
	}
	arm := func() sramcapture.Config {
		t.Helper()
		if err := b.Acquirer().Arm(); err != nil {
			t.Fatal(err)
		}
		return m.armed[len(m.armed)-1]
	}
	before := arm()
	cal.Offset[0][0], cal.Offset[0][1] = -4.5, 6.5 // as Observe leaves them
	learned := arm()
	if learned.TriggerLevel != uint8(math.Round(b.levelScale(0).Word(1)+6.5)) || learned.TriggerLevel == before.TriggerLevel || learned.TriggerHysteresis <= before.TriggerHysteresis {
		t.Errorf("level %d band %d, with the offsets known %d band %d", before.TriggerLevel, before.TriggerHysteresis, learned.TriggerLevel, learned.TriggerHysteresis)
	}
	gen := b.StageGen()
	if again := arm(); again.TriggerLevel != learned.TriggerLevel || b.StageGen() != gen {
		t.Errorf("nothing new, but planned again")
	}
}

// A small square triggers on its edges at every level between its bottom and its
// top but the few codes at the side the edge comes from, which the re-arm band
// takes, and beyond either end nothing fires. 0 to 3.3 V at 5 V/div fired without an
// edge at 5 V, and did not trigger at 1.2 V.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func TestASmallSquareTriggersBetweenItsLevels(t *testing.T) {
	const period, rearm, rail = 2000, 6, 3 // samples, codes, codes
	rng := rand.New(rand.NewPCG(1, 2))
	for _, vdiv := range levelRanges {
		top := 3.3 // volts, or .66 divisions of a finer range
		if vdiv < 1 {
			top = .66 * vdiv
		}
		for _, decim := range []int{1, 16} {
			b, raw := coredBoard(t, offsetFrontEnd{vdiv: [2]float64{vdiv, vdiv}}, decim)
			codes := top / vdiv * CodesPerDiv
			for ch := range 2 {
				for _, slope := range []hal.Slope{hal.Rising, hal.Falling} {
					for lv := -8.0; lv <= codes+8; lv++ {
						if err := b.Trigger().Program(levelSpec(ch, slope, lv/CodesPerDiv*vdiv)); err != nil {
							t.Fatal(err)
						}
						c := b.Staged()
						f := comparator(&c, 20*period, func(i int) uint8 {
							v := 128 + min(max(rng.NormFloat64()*.4, -1.2), 1.2)
							if i%period >= period/2 {
								v += codes
							}
							return raw(ch, i, v)
						})
						away := 0 // fires that no edge stands at
						for _, i := range f {
							d := i % period
							if slope == hal.Rising {
								d = (i + period/2) % period
							}
							if d > 12 {
								away++
							}
						}
						what := fmt.Sprintf("%g V/div, decimated by %d, C%d %v, level %g of 0 to %.3g codes", vdiv, decim, ch+1, slope, lv, codes)
						over := lv // codes from the side the edge comes from
						if slope == hal.Falling {
							over = codes - lv
						}
						switch {
						case over < -rail || over > codes+rail:
							if len(f) != 0 {
								t.Errorf("%s: %d fires beyond the signal", what, len(f))
							}
						case over >= rearm && over <= codes-rail:
							if away != 0 || len(f) < 19 {
								t.Errorf("%s: %d fires for 20 edges, %d of them at none", what, len(f), away)
							}
						}
					}
				}
			}
		}
	}
}

// averagedComparator is the stream image's edge comparator on a decimated capture
// (selected_trigger under STREAM_CAPTURE): sram_edge_pair on the precision filter's
// words, each an average over the cores, without the sustain.
func averagedComparator(c *sramcapture.Config, n int, raw func(i int) uint8) []int {
	const word = 20 // samples: every core four times
	at := *c
	at.DecimationLog2 = 0
	fires := comparator(&at, n/word, func(i int) uint8 {
		sum := 0
		for k := range word {
			sum += int(raw(i*word + k))
		}
		return uint8((sum + word/2) / word)
	})
	for i := range fires {
		fires[i] *= word
	}
	return fires
}

// Peak detect runs on the stream image, whose comparator reads averages over the cores:
// it fires at the level set too, which takes the level without the cores' offsets. Sent
// with them it fired .26 divisions above on a rising edge, .18 below on a falling one.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-011, REQ-SDS-016
func TestThePeakStreamFiresAtTheLevelSet(t *testing.T) {
	b, _, _, _ := newPeakBoard(t)
	b.SetFrontEnd(offsetFrontEnd{vdiv: [2]float64{1, 1}})
	cal := &InterleaveCalibration{Vdiv: [2]float64{1, 1}}
	cal.Offset[0] = [5]float64{-4.5, 6.5, -4.4, 5.4, -3}
	b.SetInterleaveCalibration(cal)
	for _, slope := range []hal.Slope{hal.Rising, hal.Falling} {
		stagePeak(t, b, 500e-6, slope)
		for _, div := range []float64{-2, 0, .4, 2.5} {
			if err := b.Trigger().Program(levelSpec(0, slope, div)); err != nil {
				t.Fatal(err)
			}
			at := b.levelScale(0).Word(div)
			ramp := func(i int) float64 {
				v := float64(i)/100 - 20
				if slope == hal.Falling {
					v = -v
				}
				return at + v
			}
			c := b.Staged()
			f := averagedComparator(&c, 4000, func(i int) uint8 { return uint8(math.Round(min(max(ramp(i)+cal.Offset[0][i%5], 0), 255))) })
			if len(f) != 1 || math.Abs(ramp(f[0])-at) > 1.1 {
				t.Errorf("%v, level %g div, code %d for %.1f: fires at %v", slope, div, c.TriggerLevel, at, f)
			}
		}
	}
}

// In every plan a square of .3 divisions triggers from its middle, and one of four
// divisions at every level from .2 divisions above the side that the edge comes from to
// the other side: the re-arm band spans the cores only where one core alone fires.
// Peak detect kept that band, and did not trigger in the lowest .52 divisions.
// TRLC-LINKS: REQ-SDS-010, REQ-SDS-011, REQ-SDS-016
func TestTheReArmBandOfEveryPlan(t *testing.T) {
	const period, rearm, rail = 2000, 5, 1 // samples, codes, codes
	offsets := [2][5]float64{{-4.5, 6.5, -4.4, 5.4, -3}, {.8, -2.6, 1.2, .7, -.1}}
	type edges = func(c *sramcapture.Config, n int, raw func(i int) uint8) []int
	plans := map[string]func(t *testing.T) (*Board, edges){}
	for name, decim := range map[string]int{"full rate": 1, "decimated": 16} {
		plans[name] = func(t *testing.T) (*Board, edges) {
			t.Helper()
			b, _ := coredBoard(t, offsetFrontEnd{vdiv: [2]float64{1, 1}}, decim)
			return b, comparator
		}
	}
	for name, tdiv := range map[string]float64{"peak detect, 500 us/div": 500e-6, "peak detect, 10 ms/div": 10e-3} {
		plans[name] = func(t *testing.T) (*Board, edges) {
			t.Helper()
			b, _, _, _ := newPeakBoard(t)
			b.SetFrontEnd(offsetFrontEnd{vdiv: [2]float64{1, 1}})
			stagePeak(t, b, tdiv, hal.Rising)
			return b, averagedComparator
		}
	}
	for name, plan := range plans {
		t.Run(name, func(t *testing.T) {
			b, fires := plan(t)
			cal := &InterleaveCalibration{Vdiv: [2]float64{1, 1}}
			for ch := range offsets {
				for k, off := range offsets[ch] {
					cal.Offset[ch][k] = off
				}
			}
			b.SetInterleaveCalibration(cal)
			rng := rand.New(rand.NewPCG(3, 4))
			check := func(ch int, slope hal.Slope, low, codes, over float64) {
				t.Helper()
				lv := low + over
				if slope == hal.Falling {
					lv = low + codes - over
				}
				if err := b.Trigger().Program(levelSpec(ch, slope, (lv-128)/CodesPerDiv)); err != nil {
					t.Fatal(err)
				}
				c := b.Staged()
				f := fires(&c, 20*period, func(i int) uint8 {
					v := low + min(max(rng.NormFloat64()*.4, -1.2), 1.2)
					if i%period >= period/2 {
						v += codes
					}
					return uint8(math.Round(v + offsets[ch][i%5]))
				})
				for _, i := range f {
					if slope == hal.Rising {
						i += period / 2
					}
					if i%period > 40 {
						t.Errorf("C%d %v, %g codes from %g, level %g in: a fire at no edge", ch+1, slope, codes, low, over)
						return
					}
				}
				if len(f) < 19 || len(f) > 20 {
					t.Errorf("C%d %v, %g codes from %g, level %g in: %d fires for 20 edges (level %d, band %d)", ch+1, slope, codes, low, over, len(f), c.TriggerLevel, c.TriggerHysteresis)
				}
			}
			for ch := range 2 {
				for _, slope := range []hal.Slope{hal.Rising, hal.Falling} {
					for low := 120.0; low < 121; low += .1 { // wherever the middle lies between two codes
						check(ch, slope, low, 7.5, 3.75)
					}
					for over := float64(rearm); over <= 100-rail; over++ {
						check(ch, slope, 78, 100, over)
					}
				}
			}
		})
	}
}

// A pulse fires on the same comparator's crossings: its band follows the plan too, and
// a receiver of its own on the raw samples keeps the cores' span.
// TRLC-LINKS: REQ-SDS-011, REQ-SDS-016
func TestTheReArmBandOfAPulse(t *testing.T) {
	for decim, want := range map[int]uint8{1: 13, 16: minHysteresis} {
		b, _ := coredBoard(t, offsetFrontEnd{vdiv: [2]float64{1, 1}}, decim)
		tp := &trigPart{edge: edgeLevel{pair: true, least: minHysteresis}}
		b.planHysteresis(&tp.cfg, minHysteresis)
		var c sramcapture.Config
		composeInto(&c, &b.planned, tp)
		if c.TriggerHysteresis != want {
			t.Errorf("decimated by %d: band %d, want %d", decim, c.TriggerHysteresis, want)
		}
		tp.edge = edgeLevel{}
		if composeInto(&c, &b.planned, tp); c.TriggerHysteresis != 13 {
			t.Errorf("a receiver's, decimated by %d: band %d", decim, c.TriggerHysteresis)
		}
	}
}
