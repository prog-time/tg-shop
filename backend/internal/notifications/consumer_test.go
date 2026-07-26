package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/prog-time/tg-shop/backend/internal/rabbit"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testPayload() OrderCreatedPayload {
	return OrderCreatedPayload{
		OutboxID:     42,
		OrderID:      7,
		OrderNumber:  "ORD-000007",
		TelegramID:   987654321,
		Total:        "1234.56",
		DeliveryName: "Курьером",
	}
}

func mustMarshal(t *testing.T, p OrderCreatedPayload) []byte {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return b
}

func newDelivery(body []byte, headers amqp.Table, ack *fakeAcknowledger) amqp.Delivery {
	return amqp.Delivery{
		Body:         body,
		Headers:      headers,
		DeliveryTag:  1,
		Acknowledger: ack,
	}
}

func TestConsumer_Handle_HappyPath_SendsAndMarksDispatched(t *testing.T) {
	dispatches := newFakeDispatchStore()
	telegram := &fakeTelegram{}
	pub := &fakePublisher{}
	ack := &fakeAcknowledger{}

	c := &Consumer{Publisher: pub, Dispatches: dispatches, Telegram: telegram, Logger: testLogger()}
	payload := testPayload()
	d := newDelivery(mustMarshal(t, payload), nil, ack)

	c.Handle(context.Background(), d)

	if telegram.callCount() != 1 {
		t.Fatalf("telegram called %d times, want 1", telegram.callCount())
	}
	if telegram.calls[0].chatID != payload.TelegramID {
		t.Fatalf("telegram chatID = %d, want %d", telegram.calls[0].chatID, payload.TelegramID)
	}
	dispatched, _ := dispatches.IsDispatched(context.Background(), payload.OutboxID)
	if !dispatched {
		t.Fatalf("expected outbox_id %d marked dispatched", payload.OutboxID)
	}
	if len(ack.acked) != 1 {
		t.Fatalf("acked %d times, want 1", len(ack.acked))
	}
	if len(pub.published) != 0 {
		t.Fatalf("expected no republish on happy path, got %d", len(pub.published))
	}
}

func TestConsumer_Handle_AlreadyDispatched_SkipsTelegramAndAcks(t *testing.T) {
	dispatches := newFakeDispatchStore()
	payload := testPayload()
	if err := dispatches.MarkDispatched(context.Background(), payload.OutboxID); err != nil {
		t.Fatalf("seed MarkDispatched: %v", err)
	}
	telegram := &fakeTelegram{}
	ack := &fakeAcknowledger{}

	c := &Consumer{Publisher: &fakePublisher{}, Dispatches: dispatches, Telegram: telegram, Logger: testLogger()}
	d := newDelivery(mustMarshal(t, payload), nil, ack)

	c.Handle(context.Background(), d)

	if telegram.callCount() != 0 {
		t.Fatalf("telegram called %d times, want 0 — this is the idempotency guarantee under test", telegram.callCount())
	}
	if len(ack.acked) != 1 {
		t.Fatalf("acked %d times, want 1", len(ack.acked))
	}
}

func TestConsumer_Handle_TelegramFailure_DoesNotMarkDispatchedAndRoutesToRetry(t *testing.T) {
	dispatches := newFakeDispatchStore()
	telegram := &fakeTelegram{err: errors.New("network error")}
	pub := &fakePublisher{}
	ack := &fakeAcknowledger{}

	c := &Consumer{Publisher: pub, Dispatches: dispatches, Telegram: telegram, Logger: testLogger()}
	payload := testPayload()
	d := newDelivery(mustMarshal(t, payload), nil, ack)

	c.Handle(context.Background(), d)

	dispatched, _ := dispatches.IsDispatched(context.Background(), payload.OutboxID)
	if dispatched {
		t.Fatal("a failed send must not be marked dispatched — it must remain retryable")
	}
	if len(pub.published) != 1 {
		t.Fatalf("published %d messages, want 1 (retry queue)", len(pub.published))
	}
	if pub.published[0].key != rabbit.QueueNotificationsRetry {
		t.Fatalf("republish key = %q, want %q", pub.published[0].key, rabbit.QueueNotificationsRetry)
	}
	if got := retryCount(pub.published[0].headers); got != 1 {
		t.Fatalf("republished x-retry-count = %d, want 1", got)
	}
	if len(ack.acked) != 1 {
		t.Fatalf("original delivery must be acked once republished to retry, got %d acks", len(ack.acked))
	}
	if len(ack.nacked) != 0 {
		t.Fatalf("expected no native nack when republish succeeds, got %d", len(ack.nacked))
	}
}

func TestConsumer_Handle_MaxAttemptsExhausted_RoutesToDLQ(t *testing.T) {
	dispatches := newFakeDispatchStore()
	telegram := &fakeTelegram{err: errors.New("network error")}
	pub := &fakePublisher{}
	ack := &fakeAcknowledger{}

	c := &Consumer{Publisher: pub, Dispatches: dispatches, Telegram: telegram, Logger: testLogger()}
	payload := testPayload()
	// x-retry-count = MaxAttempts-1 (4) means this failed delivery is the
	// 5th attempt overall (original + 4 retries) — the cutoff.
	headers := amqp.Table{HeaderRetryCount: int32(MaxAttempts - 1)}
	d := newDelivery(mustMarshal(t, payload), headers, ack)

	c.Handle(context.Background(), d)

	if len(pub.published) != 1 {
		t.Fatalf("published %d messages, want 1 (DLQ)", len(pub.published))
	}
	if pub.published[0].key != rabbit.QueueNotificationsDLQ {
		t.Fatalf("republish key = %q, want %q", pub.published[0].key, rabbit.QueueNotificationsDLQ)
	}
	if len(ack.acked) != 1 {
		t.Fatalf("original delivery must be acked once routed to DLQ, got %d acks", len(ack.acked))
	}
}

func TestConsumer_Handle_AttemptsBelowCutoff_KeepsRetrying(t *testing.T) {
	dispatches := newFakeDispatchStore()
	telegram := &fakeTelegram{err: errors.New("network error")}
	pub := &fakePublisher{}
	ack := &fakeAcknowledger{}

	c := &Consumer{Publisher: pub, Dispatches: dispatches, Telegram: telegram, Logger: testLogger()}
	payload := testPayload()
	// x-retry-count = MaxAttempts-2 (3): this failed delivery is attempt 4
	// of 5 — still under the cutoff, must go to retry, not DLQ.
	headers := amqp.Table{HeaderRetryCount: int32(MaxAttempts - 2)}
	d := newDelivery(mustMarshal(t, payload), headers, ack)

	c.Handle(context.Background(), d)

	if pub.published[0].key != rabbit.QueueNotificationsRetry {
		t.Fatalf("republish key = %q, want %q (below cutoff)", pub.published[0].key, rabbit.QueueNotificationsRetry)
	}
	if got := retryCount(pub.published[0].headers); got != MaxAttempts-1 {
		t.Fatalf("republished x-retry-count = %d, want %d", got, MaxAttempts-1)
	}
}

func TestConsumer_Handle_MalformedPayload_RoutesStraightToDLQ(t *testing.T) {
	dispatches := newFakeDispatchStore()
	telegram := &fakeTelegram{}
	pub := &fakePublisher{}
	ack := &fakeAcknowledger{}

	c := &Consumer{Publisher: pub, Dispatches: dispatches, Telegram: telegram, Logger: testLogger()}
	d := newDelivery([]byte("not json"), nil, ack)

	c.Handle(context.Background(), d)

	if telegram.callCount() != 0 {
		t.Fatalf("telegram called %d times, want 0 for a malformed payload", telegram.callCount())
	}
	if len(pub.published) != 1 || pub.published[0].key != rabbit.QueueNotificationsDLQ {
		t.Fatalf("malformed payload should route straight to DLQ, got %+v", pub.published)
	}
	if len(ack.acked) != 1 {
		t.Fatalf("acked %d times, want 1", len(ack.acked))
	}
}

func TestConsumer_Handle_RepublishFailure_FallsBackToNativeNack(t *testing.T) {
	dispatches := newFakeDispatchStore()
	telegram := &fakeTelegram{err: errors.New("network error")}
	pub := &fakePublisher{err: errors.New("broker unreachable")}
	ack := &fakeAcknowledger{}

	c := &Consumer{Publisher: pub, Dispatches: dispatches, Telegram: telegram, Logger: testLogger()}
	d := newDelivery(mustMarshal(t, testPayload()), nil, ack)

	c.Handle(context.Background(), d)

	if len(ack.acked) != 0 {
		t.Fatalf("must not ack when republish itself fails, got %d acks", len(ack.acked))
	}
	if len(ack.nacked) != 1 {
		t.Fatalf("expected a native nack fallback, got %d", len(ack.nacked))
	}
	if !ack.nacked[0].requeue {
		t.Fatal("fallback nack should requeue rather than drop the message")
	}
}
