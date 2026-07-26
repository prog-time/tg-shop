package outbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestRelay_PollOnce_PublishesPendingRowsAndMarksThemPublished(t *testing.T) {
	store := newFakeStore(
		Row{ID: 1, EventType: "order.created", Payload: []byte(`{"outbox_id":1}`), CreatedAt: time.Now()},
		Row{ID: 2, EventType: "order.created", Payload: []byte(`{"outbox_id":2}`), CreatedAt: time.Now()},
	)
	pub := &fakePublisher{}
	relay := &Relay{Store: store, Publisher: pub, Exchange: "domain_events", Logger: testLogger()}

	if err := relay.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce: %v", err)
	}

	if len(pub.published) != 2 {
		t.Fatalf("published %d messages, want 2", len(pub.published))
	}
	for i, id := range []int64{1, 2} {
		if pub.published[i].exchange != "domain_events" || pub.published[i].key != "order.created" {
			t.Fatalf("published[%d] = %+v, want exchange domain_events key order.created", i, pub.published[i])
		}
		if !store.isPublished(id) {
			t.Fatalf("row %d not marked published", id)
		}
	}

	// A second poll must not republish already-published rows.
	if err := relay.PollOnce(context.Background()); err != nil {
		t.Fatalf("second PollOnce: %v", err)
	}
	if len(pub.published) != 2 {
		t.Fatalf("second poll republished rows: total published = %d, want 2", len(pub.published))
	}
}

func TestRelay_PollOnce_StopsBatchOnPublishFailure(t *testing.T) {
	store := newFakeStore(
		Row{ID: 1, EventType: "order.created", Payload: []byte(`{}`), CreatedAt: time.Now()},
		Row{ID: 2, EventType: "order.created", Payload: []byte(`{}`), CreatedAt: time.Now()},
	)
	pub := &fakePublisher{err: errors.New("broker unreachable")}
	relay := &Relay{Store: store, Publisher: pub, Exchange: "domain_events", Logger: testLogger()}

	if err := relay.PollOnce(context.Background()); err == nil {
		t.Fatal("expected PollOnce to return the publish error")
	}
	if store.isPublished(1) || store.isPublished(2) {
		t.Fatal("no row should be marked published when publish fails — never double-publish, retry next tick")
	}
}

func TestRelay_PollOnce_ContinuesBatchWhenMarkPublishedFails(t *testing.T) {
	store := newFakeStore(
		Row{ID: 1, EventType: "order.created", Payload: []byte(`{}`), CreatedAt: time.Now()},
		Row{ID: 2, EventType: "order.created", Payload: []byte(`{}`), CreatedAt: time.Now()},
	)
	store.markErr = errors.New("db unreachable")
	pub := &fakePublisher{}
	relay := &Relay{Store: store, Publisher: pub, Exchange: "domain_events", Logger: testLogger()}

	if err := relay.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	// Both rows still got published to the broker even though marking
	// failed for both — a bookkeeping failure doesn't abort the batch.
	if len(pub.published) != 2 {
		t.Fatalf("published %d messages, want 2", len(pub.published))
	}
}
