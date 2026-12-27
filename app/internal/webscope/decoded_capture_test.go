// ENGMODEL-OWNER-UNIT: FU-APP-WEB

package webscope

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labeth/open-sds1000cml/app/internal/sramcapture"
)

type decodedWebScope struct {
	*fakeScope
	reads, starts, recalls int
	id                     sramcapture.RecordIdentity
}

type decodedReusableScope struct {
	*decodedWebScope
	storage *sramcapture.DecodedEvent
	reused  bool
}

// TRLC-LINKS: REQ-SDS-013
func (f *decodedReusableScope) ReadDecodedBatch(context.Context, sramcapture.RecordIdentity) ([]sramcapture.DecodedEvent, error) {
	return nil, errors.New("allocating fallback used")
}

// TRLC-LINKS: REQ-SDS-013
func (f *decodedReusableScope) ReadDecodedBatchInto(ctx context.Context, id sramcapture.RecordIdentity, dst []sramcapture.DecodedEvent) (int, error) {
	if f.storage != nil {
		f.reused = f.storage == &dst[0]
	}
	f.storage = &dst[0]
	batch, err := f.decodedWebScope.ReadDecodedBatch(ctx, id)
	return copy(dst, batch), err
}

// TRLC-LINKS: REQ-SDS-013
func TestDecodedHTTPReusesConsumerStorage(t *testing.T) {
	f := &decodedReusableScope{decodedWebScope: &decodedWebScope{fakeScope: &fakeScope{}, id: sramcapture.RecordIdentity{Epoch: 7, Record: 9}}}
	rr := httptest.NewRecorder()
	newServer(f, nil, nil, nil).Handler().ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/decoded/events.bin?epoch=7&record=9", nil))
	if rr.Code != 200 || rr.Body.Len() != 64 || !f.reused {
		t.Fatal("reusable transport", rr.Code, rr.Body.Len(), f.reused)
	}
	if rr.Result().Trailer.Get("X-Decoded-Error") != "transcript stopped" {
		t.Fatal("missing terminal error")
	}
}

// TRLC-LINKS: REQ-SDS-013
func (f *decodedWebScope) BeginDecodedCapture(_ context.Context, _ sramcapture.Config) (sramcapture.RecordIdentity, error) {
	f.starts++
	return f.id, nil
}

// TRLC-LINKS: REQ-SDS-013
func (f *decodedWebScope) ReadDecodedBatch(_ context.Context, id sramcapture.RecordIdentity) ([]sramcapture.DecodedEvent, error) {
	if id != f.id {
		return nil, errors.New("stale identity")
	}
	f.reads++
	if f.reads > 1 {
		return nil, errors.New("transcript stopped")
	}
	return []sramcapture.DecodedEvent{{Epoch: id.Epoch, Protocol: 1, Kind: sramcapture.EventData, Value: 0xa5}, {Epoch: id.Epoch, Sequence: 1, Kind: sramcapture.EventLoss, Count: 3}}, nil
}

// TRLC-LINKS: REQ-SDS-013
func (f *decodedWebScope) DecodedCaptureStatus(_ context.Context, id sramcapture.RecordIdentity) (sramcapture.Metadata, error) {
	return sramcapture.Metadata{RecordID: id.Record, EventEpoch: id.Epoch, Frozen: true}, nil
}

// TRLC-LINKS: REQ-SDS-013
func (f *decodedWebScope) RecallDecodedRecord(_ context.Context, id sramcapture.RecordIdentity, _, count uint32) ([]byte, error) {
	f.recalls++
	if id != f.id {
		return nil, errors.New("stale identity")
	}
	return make([]byte, count*4), nil
}

// TRLC-LINKS: REQ-SDS-013
func (f *decodedWebScope) EndDecodedCapture(_ context.Context, _ sramcapture.RecordIdentity) error {
	return nil
}

// TRLC-LINKS: REQ-SDS-013
func TestDecodedHTTPEventsAndLoss(t *testing.T) {
	f := &decodedWebScope{fakeScope: &fakeScope{}, id: sramcapture.RecordIdentity{Epoch: 7, Record: 9}}
	h := newServer(f, nil, nil, nil).Handler()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/decoded/events.bin?epoch=7&record=9", nil))
	if rr.Code != 200 || rr.Body.Len() != 64 {
		t.Fatalf("response %d %s", rr.Code, rr.Body.String())
	}
	e, err := sramcapture.ParseDecodedEvent(rr.Body.Bytes()[32:])
	if err != nil || e.Kind != sramcapture.EventLoss || e.Count != 3 {
		t.Fatalf("loss %+v %v", e, err)
	}
	if rr.Result().Trailer.Get("X-Decoded-Error") != "transcript stopped" {
		t.Fatal("missing terminal stream error")
	}
}

// TRLC-LINKS: REQ-SDS-013
func TestDecodedHTTPGuards(t *testing.T) {
	f := &decodedWebScope{fakeScope: &fakeScope{}, id: sramcapture.RecordIdentity{Epoch: 7, Record: 9}}
	h := newServer(f, nil, nil, nil).Handler()
	for _, url := range []string{"/api/decoded/record.bin?epoch=7&words=1&offset=0", "/api/decoded/record.bin?epoch=7&record=9&words=4294967295&offset=1"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, url, nil))
		if rr.Code != 400 {
			t.Fatal(rr.Code)
		}
	}
	if f.recalls != 0 {
		t.Fatal("invalid request reached acquisition")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/decoded/start", strings.NewReader(`{} {}`)))
	if rr.Code != 400 || f.starts != 0 {
		t.Fatal("multiple JSON objects accepted")
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/decoded/record.bin?epoch=6&record=9&offset=0&words=1", nil))
	if rr.Code != 409 {
		t.Fatal("stale record accepted")
	}
}

// slowRecall holds a raw read of the record until it is let go.
type slowRecall struct {
	*decodedWebScope
	in, out chan struct{}
}

// TRLC-LINKS: REQ-SDS-013
func (f *slowRecall) RecallDecodedRecord(_ context.Context, _ sramcapture.RecordIdentity, _, count uint32) ([]byte, error) {
	f.in <- struct{}{}
	<-f.out
	return make([]byte, count*4), nil
}

// The raw words of a decoded capture are read by one client at a time: each read is
// up to 2 MB in the scope's memory.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-001
func TestOneRawReadOfADecodedCaptureAtATime(t *testing.T) {
	f := &slowRecall{&decodedWebScope{fakeScope: &fakeScope{}, id: sramcapture.RecordIdentity{Epoch: 7, Record: 9}}, make(chan struct{}, 4), make(chan struct{}, 4)}
	h := newServer(f, nil, nil, nil).Handler()
	get := func() int {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/decoded/record.bin?epoch=7&record=9&offset=0&words=4", nil))
		return rr.Code
	}
	first := make(chan int, 1)
	go func() { first <- get() }()
	<-f.in
	f.out <- struct{}{} // for the second read, if it gets that far
	if code := get(); code != http.StatusServiceUnavailable {
		t.Errorf("a second read beside the first: %d", code)
	}
	f.out <- struct{}{}
	if code := <-first; code != http.StatusOK {
		t.Errorf("the first read: %d", code)
	}
	if code := get(); code != http.StatusOK {
		t.Errorf("a read after it: %d", code)
	}
}

// slowEvents holds each read of the events until it is let go.
type slowEvents struct {
	*decodedWebScope
	in, out chan struct{}
}

// TRLC-LINKS: REQ-SDS-013
func (f *slowEvents) ReadDecodedBatch(ctx context.Context, _ sramcapture.RecordIdentity) ([]sramcapture.DecodedEvent, error) {
	f.in <- struct{}{}
	select {
	case <-f.out:
	case <-ctx.Done():
	}
	return nil, errors.New("over")
}

// The events of a decoded capture are read by two clients at a time at most: each
// takes some 300 KB of the scope's memory for as long as it stays.
// TRLC-LINKS: REQ-SDS-013, REQ-SDS-001
func TestFewReadersOfADecodedCapturesEvents(t *testing.T) {
	f := &slowEvents{&decodedWebScope{fakeScope: &fakeScope{}, id: sramcapture.RecordIdentity{Epoch: 7, Record: 9}}, make(chan struct{}, 9), make(chan struct{}, 9)}
	h := newServer(f, nil, nil, nil).Handler()
	get := func(ctx context.Context) int {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/decoded/events.bin?epoch=7&record=9", nil))
		return rr.Code
	}
	done := make(chan int, eventReadsMax)
	for range eventReadsMax {
		go func() { done <- get(t.Context()) }()
		<-f.in
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel() // the one too many does not wait, if it gets that far
	if code := get(gone); code != http.StatusServiceUnavailable {
		t.Errorf("one more: %d", code)
	}
	f.out <- struct{}{}
	f.out <- struct{}{}
	for range eventReadsMax {
		if code := <-done; code != http.StatusConflict {
			t.Errorf("a reader: %d", code)
		}
	}
	if code := get(gone); code == http.StatusServiceUnavailable {
		t.Error("no place after they left")
	}
}
