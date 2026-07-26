package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Publisher is the subset of *amqp.Channel Relay needs. Narrowed to an
// interface so unit tests substitute a fake instead of a live RabbitMQ
// channel — see fake_store_test.go.
type Publisher interface {
	PublishWithContext(ctx context.Context, exchange, key string, mandatory, immediate bool, msg amqp.Publishing) error
}

// defaultPollInterval matches issue #8's implementation guidance.
const defaultPollInterval = 2 * time.Second

// defaultBatchSize bounds how many pending rows one poll fetches, so a large
// backlog is drained incrementally rather than loaded unbounded into memory.
const defaultBatchSize = 100

// Relay implements the Outbox Module's publishing half (docs/architecture.md
// L3): polls `outbox` for pending rows and publishes each to Exchange with
// routing key = the row's own event_type, marking it published immediately
// after. worker runs as a single instance (no replicas anywhere in this
// project's docker-compose), so a plain poll-and-publish loop is correct —
// no FOR UPDATE SKIP LOCKED multi-consumer safety is needed for a scenario
// that doesn't exist in this architecture.
type Relay struct {
	Store     Store
	Publisher Publisher
	// Exchange is the RabbitMQ exchange every row is published to —
	// rabbit.ExchangeDomainEvents in production.
	Exchange     string
	Logger       *slog.Logger
	PollInterval time.Duration
	BatchSize    int
}

// Run polls on a fixed interval until ctx is cancelled.
func (r *Relay) Run(ctx context.Context) {
	interval := r.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := r.PollOnce(ctx); err != nil {
				r.Logger.Error("outbox relay: poll failed", "err", err)
			}
		}
	}
}

// PollOnce fetches one batch of pending rows and publishes+marks each in
// turn, per-row rather than as a single all-or-nothing batch: a mid-batch
// crash — or a mid-batch publish failure once the broker goes away — leaves
// only the remaining rows still 'pending'. It never double-publishes a row
// already marked published, since the mark always happens immediately after
// that row's own successful publish, never batched at the end.
func (r *Relay) PollOnce(ctx context.Context) error {
	limit := r.BatchSize
	if limit <= 0 {
		limit = defaultBatchSize
	}

	rows, err := r.Store.FetchPending(ctx, limit)
	if err != nil {
		return fmt.Errorf("fetch pending outbox rows: %w", err)
	}

	for _, row := range rows {
		if err := r.Publisher.PublishWithContext(ctx, r.Exchange, row.EventType, false, false, amqp.Publishing{
			ContentType:  "application/json",
			DeliveryMode: amqp.Persistent,
			Body:         row.Payload,
		}); err != nil {
			// Broker is very likely unreachable — stop this batch rather
			// than burn through the remaining rows one publish failure at a
			// time; every row here is still 'pending' and gets retried
			// next tick.
			return fmt.Errorf("publish outbox row %d: %w", row.ID, err)
		}

		if err := r.Store.MarkPublished(ctx, row.ID); err != nil {
			// The row is durably in RabbitMQ now but Postgres didn't record
			// that. It stays 'pending' and gets refetched and republished
			// next tick — an extra delivery the idempotent notifications
			// consumer already tolerates (see internal/notifications).
			// Log and continue with the rest of the batch rather than
			// aborting on a bookkeeping failure alone.
			r.Logger.Error("outbox relay: mark published failed after successful publish", "outbox_id", row.ID, "event_type", row.EventType, "err", err)
			continue
		}
	}
	return nil
}
