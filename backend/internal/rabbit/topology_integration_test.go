package rabbit

import (
	"context"
	"os"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// TestDeclareTopology_Integration exercises the real exchange/queue/binding
// declarations against a live RabbitMQ broker, then a real publish/consume
// round trip through the domain_events -> notifications binding: nothing
// here can be meaningfully faked, since the whole point is whether the
// broker actually routes a message the way the declarations claim.
//
// Gated behind TEST_RABBITMQ_URL, mirroring TEST_DATABASE_URL/
// TEST_MINIO_ENDPOINT's pattern elsewhere in this codebase. Verification
// procedure used for this change:
//
//	docker run -d --rm -p 15673:5672 --name tgshop-rabbit-it \
//	  rabbitmq:4-management-alpine
//	TEST_RABBITMQ_URL=amqp://guest:guest@localhost:15673/ \
//	  go test ./internal/rabbit/... -run TestDeclareTopology_Integration -v
//	docker stop tgshop-rabbit-it
func TestDeclareTopology_Integration(t *testing.T) {
	url := os.Getenv("TEST_RABBITMQ_URL")
	if url == "" {
		t.Skip("TEST_RABBITMQ_URL not set; skipping live-RabbitMQ test (see doc comment)")
	}

	conn, err := Dial(url)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ch, err := conn.Channel()
	if err != nil {
		t.Fatalf("Channel: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })

	if err := DeclareTopology(ch); err != nil {
		t.Fatalf("DeclareTopology: %v", err)
	}
	// Declaring twice with identical arguments must not error — worker calls
	// this on every startup.
	if err := DeclareTopology(ch); err != nil {
		t.Fatalf("DeclareTopology (second call): %v", err)
	}

	t.Cleanup(func() {
		cleanupCh, cerr := conn.Channel()
		if cerr != nil {
			return
		}
		defer func() { _ = cleanupCh.Close() }()
		_, _ = cleanupCh.QueueDelete(QueueNotifications, false, false, false)
		_, _ = cleanupCh.QueueDelete(QueueNotificationsRetry, false, false, false)
		_, _ = cleanupCh.QueueDelete(QueueNotificationsDLQ, false, false, false)
		_ = cleanupCh.ExchangeDelete(ExchangeDomainEvents, false, false)
	})

	body := []byte(`{"outbox_id":1}`)
	if err := ch.PublishWithContext(context.Background(), ExchangeDomainEvents, RoutingKeyOrderCreated, false, false, amqp.Publishing{
		ContentType: "application/json",
		Body:        body,
	}); err != nil {
		t.Fatalf("publish to %s: %v", ExchangeDomainEvents, err)
	}

	deliveries, err := ch.Consume(QueueNotifications, "", true, false, false, false, nil)
	if err != nil {
		t.Fatalf("consume %s: %v", QueueNotifications, err)
	}

	select {
	case d := <-deliveries:
		if string(d.Body) != string(body) {
			t.Fatalf("delivered body = %s, want %s", d.Body, body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for message on notifications queue — binding not working")
	}
}

// TestRetryQueueTTLRedeliversToMainQueue proves the dead-letter-TTL retry
// mechanism end to end: a message published straight to
// notifications.retry (exactly what internal/notifications.Consumer does on
// a processing failure) expires after RetryTTL and re-lands in the main
// notifications queue automatically, with no RabbitMQ plugin involved.
// Because RetryTTL is 30s this test takes >30s — expected for an
// integration test gated behind TEST_RABBITMQ_URL, never part of the
// default `go test ./...` run.
func TestRetryQueueTTLRedeliversToMainQueue(t *testing.T) {
	url := os.Getenv("TEST_RABBITMQ_URL")
	if url == "" {
		t.Skip("TEST_RABBITMQ_URL not set; skipping live-RabbitMQ test (see TestDeclareTopology_Integration's doc comment)")
	}
	if testing.Short() {
		t.Skip("skipping >30s retry-TTL round trip in -short mode")
	}

	conn, err := Dial(url)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ch, err := conn.Channel()
	if err != nil {
		t.Fatalf("Channel: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })

	if err := DeclareTopology(ch); err != nil {
		t.Fatalf("DeclareTopology: %v", err)
	}
	t.Cleanup(func() {
		cleanupCh, cerr := conn.Channel()
		if cerr != nil {
			return
		}
		defer func() { _ = cleanupCh.Close() }()
		_, _ = cleanupCh.QueueDelete(QueueNotifications, false, false, false)
		_, _ = cleanupCh.QueueDelete(QueueNotificationsRetry, false, false, false)
		_, _ = cleanupCh.QueueDelete(QueueNotificationsDLQ, false, false, false)
		_ = cleanupCh.ExchangeDelete(ExchangeDomainEvents, false, false)
	})

	deliveries, err := ch.Consume(QueueNotifications, "", true, false, false, false, nil)
	if err != nil {
		t.Fatalf("consume %s: %v", QueueNotifications, err)
	}

	body := []byte(`{"outbox_id":2}`)
	// Publish directly to the retry queue via the default exchange (routing
	// key = queue name), exactly as the consumer does on a processing
	// failure.
	if err := ch.PublishWithContext(context.Background(), "", QueueNotificationsRetry, false, false, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Headers:      amqp.Table{"x-retry-count": int32(1)},
		Body:         body,
	}); err != nil {
		t.Fatalf("publish to %s: %v", QueueNotificationsRetry, err)
	}

	select {
	case d := <-deliveries:
		if string(d.Body) != string(body) {
			t.Fatalf("redelivered body = %s, want %s", d.Body, body)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("message did not redeliver to notifications queue within 40s of the 30s retry TTL")
	}
}
