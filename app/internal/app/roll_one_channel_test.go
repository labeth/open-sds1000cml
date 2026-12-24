// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/labeth/open-dso-core/hal"
	"github.com/labeth/open-dso-core/hal/simboard"
	"github.com/labeth/open-dso-core/instrument"
	"github.com/labeth/open-dso-core/sample"
	"github.com/labeth/open-dso-core/webserver/wire"
	"github.com/labeth/open-sds1000cml/app/internal/board/acq"
)

// rollingBoard is the simulated board with a roll stream as this scope's:
// both channels streamed whichever is on (acq.PlanRoll).
type rollingBoard struct {
	*simboard.Board
	n     int // the channels streamed
	first uint64
}

func (b *rollingBoard) Streamer() (hal.Streamer, bool) { return b, true }
func (b *rollingBoard) Planner() hal.Planner           { return rollPlanner{b.Board.Planner()} }
func (b *rollingBoard) Acquirer() hal.Acquirer         { return rollAcquirer{b.Board.Acquirer()} }

type rollPlanner struct{ hal.Planner }

func (p rollPlanner) Plan(r hal.Request) (hal.Plan, error) {
	if r.Mode != hal.RollMode {
		return p.Planner.Plan(r)
	}
	roll := acq.PlanRoll(r.TimePerDivS)
	r.Channels = []int{0, 1}
	return hal.Plan{
		Request: r, Mode: hal.RollMode, SampleS: roll.SampleS, Depth: roll.Chunk, AcqDecim: 1 << roll.Log,
		WinSamples: roll.Screen, Content: sample.ContentSetOf(sample.RawDecimated),
	}, nil
}

// rollAcquirer has nothing to configure for a roll: the stream is the
// board's own.
type rollAcquirer struct{ hal.Acquirer }

func (a rollAcquirer) Configure(p hal.Plan) error {
	if p.Mode == hal.RollMode {
		return nil
	}
	return a.Acquirer.Configure(p)
}

func (*rollingBoard) Kinds() []hal.Payload { return []hal.Payload{hal.PayloadCodes} }

func (b *rollingBoard) Start(s hal.StreamSpec) error {
	b.n = len(s.Channels)
	return nil
}

func (b *rollingBoard) Lease(ctx context.Context) (hal.StreamBlock, error) {
	select {
	case <-ctx.Done():
		return hal.StreamBlock{}, ctx.Err()
	case <-time.After(10 * time.Millisecond):
	}
	const n = 200
	out := hal.StreamBlock{Payload: hal.PayloadCodes, First: b.first, Bytes: make([]byte, n*b.n)}
	for range b.n {
		out.Formats = append(out.Formats, sample.Format8)
	}
	for i := range out.Bytes {
		out.Bytes[i] = byte(i)
	}
	b.first += n
	return out, nil
}

func (*rollingBoard) Release(hal.StreamBlock)  {}
func (*rollingBoard) Stop() error              { return nil }
func (*rollingBoard) Faults() hal.StreamFaults { return hal.StreamFaults{} }

// With one channel on, a rolling scope still gives the page its pictures:
// the channel that is on in its own place, on the page and for the display,
// whichever it is. The roll frame had the one trace alone, and every request
// for it ended in a panic.
// TRLC-LINKS: REQ-SDS-164, REQ-SDS-163
func TestTheRollViewOfOneChannelReachesThePage(t *testing.T) {
	for on := range 2 {
		t.Run(fmt.Sprintf("CH%d", on+1), func(t *testing.T) {
			env, url := pageRigOn(t, func(b *simboard.Board) hal.Board { return &rollingBoard{Board: b} })
			if err := env.Model.Change(func(st *instrument.State) error { st.Channels[1-on].On = false; return nil }); err != nil {
				t.Fatal(err)
			}
			env.Model.SetTdiv(10e-3)
			for end := time.Now().Add(60 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				rolls, traces := false, 0
				env.Frames.WithFrame(func(f *sample.Frame) {
					if rolls = f != nil && f.Flags.Has(sample.Roll); rolls {
						traces = len(f.Traces)
						if traces == 2 && (f.Traces[on].Ch != on || f.Traces[on].Unread || !f.Traces[1-on].Unread) {
							t.Errorf("the traces are not in their channels' places: %d, %d", f.Traces[0].Ch, f.Traces[1].Ch)
						}
					}
				})
				if rolls {
					if traces != 2 {
						t.Errorf("the display's frame has %d traces of 2", traces)
					}
					break
				}
				if time.Now().After(end) {
					t.Fatal("no roll frame")
				}
			}
			for _, q := range []string{"since=0&cols=2048&full=1", "since=0&cols=800", "raw=1"} {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"/api/frame.bin?"+q, nil)
				if err != nil {
					t.Fatal(err)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Errorf("%s: %v", q, err)
					continue
				}
				b, err := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if err != nil || len(b) < 8 {
					t.Errorf("%s: %d bytes: %v", q, len(b), err)
					continue
				}
				var h wire.FrameHeader
				if err := json.Unmarshal(b[8:8+binary.LittleEndian.Uint32(b[4:])], &h); err != nil {
					t.Fatal(err)
				}
				if h.Unchanged || len(h.Segs) == 0 || h.Segs[0].N < 100 {
					t.Errorf("%s: no picture: %+v", q, h)
				}
			}
		})
	}
}
