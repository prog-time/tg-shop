// Package notifications is the Notifications Module (docs/architecture.md
// L3 — Components of Backend API): a RabbitMQ consumer, not a sender in its
// own right. It reads `order.created` events off the queue the outbox relay
// (internal/outbox) publishes to, sends the customer a Telegram message, and
// handles retry/DLQ on failure. Per the module's documented rule, processing
// is idempotent — a redelivered message never sends a second notification
// (see Consumer.Handle and migrations/00014_notification_dispatches.sql).
package notifications

import (
	"context"
	"fmt"
	"time"
)

// OrderCreatedPayload is the exact wire shape of an `order.created` outbox
// event's payload — the fixed contract shared with the orders half of issue
// #8 (the orders package writes this same shape into `outbox.payload`, in
// its own transaction). outbox_id here is the same value as the outbox
// row's own id column; it is this package's idempotency key against
// notification_dispatches — never the AMQP delivery tag or any other
// RabbitMQ-internal identifier, since neither is stable across
// redelivery/requeue.
type OrderCreatedPayload struct {
	OutboxID     int64     `json:"outbox_id"`
	OrderID      int64     `json:"order_id"`
	OrderNumber  string    `json:"order_number"`
	TelegramID   int64     `json:"telegram_id"`
	Total        string    `json:"total"`
	DeliveryName string    `json:"delivery_name"`
	CreatedAt    time.Time `json:"created_at"`
}

// BuildMessage renders the customer-facing Telegram text for an
// order.created event. Deliberately simple — a full itemized receipt is out
// of scope for issue #8.
func BuildMessage(p OrderCreatedPayload) string {
	return fmt.Sprintf("Заказ %s на сумму %s ₽ принят! Способ доставки: %s.", p.OrderNumber, p.Total, p.DeliveryName)
}

// DispatchStore is the idempotency-marker persistence contract Consumer
// depends on. *Repo (see repo.go) is the production implementation backed by
// pgx; tests substitute an in-memory fake (see fake_store_test.go).
type DispatchStore interface {
	// IsDispatched reports whether outboxID already has a
	// notification_dispatches row — i.e. an earlier delivery of this exact
	// outbox event already sent the Telegram message.
	IsDispatched(ctx context.Context, outboxID int64) (bool, error)
	// MarkDispatched records outboxID as dispatched. Called only after a
	// successful (2xx) Telegram send — never before (see Consumer.Handle).
	MarkDispatched(ctx context.Context, outboxID int64) error
}

// TelegramClient sends a chat message via the Bot API. *BotClient (see
// telegram.go) is the production implementation; tests substitute a fake.
type TelegramClient interface {
	SendMessage(ctx context.Context, chatID int64, text string) error
}
