package notifications

import (
	"context"
	"encoding/json"
	"log/slog"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/prog-time/tg-shop/backend/internal/rabbit"
)

// HeaderRetryCount is the custom AMQP header the consumer increments each
// time it republishes a failed message to rabbit.QueueNotificationsRetry.
// Absent on a message's first delivery (treated as 0).
const HeaderRetryCount = "x-retry-count"

// MaxAttempts is the maximum number of times a message is delivered to this
// consumer before it is routed to the DLQ instead of the retry queue: the
// original delivery (HeaderRetryCount absent, i.e. 0) plus 4 retries
// (HeaderRetryCount 1..4 on redelivery). On the 5th failed attempt — the
// attempt that would set HeaderRetryCount to 5 — the message goes to the
// DLQ instead of back to the retry queue.
const MaxAttempts = 5

// Publisher is the subset of *amqp.Channel this package needs to republish a
// failed delivery to the retry queue or the DLQ. Narrowed to an interface so
// unit tests substitute a fake instead of a live RabbitMQ channel — see
// fake_store_test.go.
type Publisher interface {
	PublishWithContext(ctx context.Context, exchange, key string, mandatory, immediate bool, msg amqp.Publishing) error
}

// Consumer implements the Notifications Module (docs/architecture.md L3):
// reads order.created events off rabbit.QueueNotifications and sends the
// customer a Telegram message, idempotently and with retry/DLQ on failure
// (see the Dynamic view in docs/architecture.md and issue #8).
type Consumer struct {
	Publisher  Publisher
	Dispatches DispatchStore
	Telegram   TelegramClient
	Logger     *slog.Logger
}

// Run consumes deliveries until ctx is cancelled or the channel closes.
// deliveries is produced by the caller's Channel.Consume(rabbit.QueueNotifications, ...)
// (see cmd/worker/main.go) — kept out of this type so unit tests can drive
// Handle directly with synthetic amqp.Delivery values instead of a live
// RabbitMQ connection.
func (c *Consumer) Run(ctx context.Context, deliveries <-chan amqp.Delivery) {
	for {
		select {
		case <-ctx.Done():
			return
		case d, ok := <-deliveries:
			if !ok {
				return
			}
			c.Handle(ctx, d)
		}
	}
}

// Handle processes one delivery through the check-send-mark sequence
// documented on issue #8:
//  1. parse payload.outbox_id
//  2. check notification_dispatches — if already there, ack without calling
//     Telegram (the actual idempotency guarantee this consumer needs to
//     provide)
//  3. call Telegram sendMessage
//  4. only on a successful 2xx response, insert the dispatch marker, then
//     ack
//  5. on any failure, route through retry/DLQ instead of a bare native
//     nack (native requeue would redeliver immediately in a hot loop with
//     no backoff — the retry queue's 30s TTL is what gives this a delay).
//
// The dispatch marker is deliberately never written before step 3: that
// ordering would let a crash between the insert and the actual send
// silently and permanently drop a customer's order confirmation, which is
// worse than the narrow, single-instance-only race of two near-simultaneous
// redeliveries both passing the check before either inserts (see
// migrations/00014_notification_dispatches.sql's own comment — not solved
// here, matching the outbox relay's "don't over-engineer for a
// multi-instance scenario that doesn't exist" reasoning, since worker also
// runs as a single instance).
func (c *Consumer) Handle(ctx context.Context, d amqp.Delivery) {
	var payload OrderCreatedPayload
	if err := json.Unmarshal(d.Body, &payload); err != nil {
		// Not retryable: the payload will never parse differently on
		// redelivery, so this goes straight to the DLQ rather than
		// through a pointless 30s retry cycle first.
		c.Logger.Error("notifications: malformed order.created payload, routing to DLQ", "err", err)
		c.deadLetter(ctx, d)
		return
	}
	log := c.Logger.With("outbox_id", payload.OutboxID, "order_id", payload.OrderID)

	dispatched, err := c.Dispatches.IsDispatched(ctx, payload.OutboxID)
	if err != nil {
		log.Error("notifications: check dispatch status failed", "err", err)
		c.retryOrDeadLetter(ctx, d, log)
		return
	}
	if dispatched {
		log.Debug("notifications: already dispatched, skipping duplicate send")
		c.ack(d, log)
		return
	}

	if err := c.Telegram.SendMessage(ctx, payload.TelegramID, BuildMessage(payload)); err != nil {
		log.Warn("notifications: telegram sendMessage failed", "err", err)
		c.retryOrDeadLetter(ctx, d, log)
		return
	}

	if err := c.Dispatches.MarkDispatched(ctx, payload.OutboxID); err != nil {
		// The message was already sent successfully — acking anyway is
		// deliberate. Routing this through retry would call Telegram a
		// second time, which is worse than a missing bookkeeping row: it
		// would actually violate the "no second notification" acceptance
		// criterion instead of just risking it in a race that can't happen
		// on a single worker instance.
		log.Error("notifications: mark dispatched failed after a successful send", "err", err)
	}
	c.ack(d, log)
}

func (c *Consumer) ack(d amqp.Delivery, log *slog.Logger) {
	if err := d.Ack(false); err != nil {
		log.Error("notifications: ack failed", "err", err)
	}
}

// retryOrDeadLetter republishes d to rabbit.QueueNotificationsRetry
// (incrementing HeaderRetryCount) or, once MaxAttempts is reached, to
// rabbit.QueueNotificationsDLQ — then acks the original delivery either way,
// so it doesn't stay live on the main queue while its republished copy is
// also in flight.
func (c *Consumer) retryOrDeadLetter(ctx context.Context, d amqp.Delivery, log *slog.Logger) {
	attempt := retryCount(d.Headers) + 1 // this failed delivery's attempt number, 1-indexed
	headers := copyHeaders(d.Headers)
	headers[HeaderRetryCount] = int32(attempt)

	target := rabbit.QueueNotificationsRetry
	if attempt >= MaxAttempts {
		target = rabbit.QueueNotificationsDLQ
	}

	if err := c.publish(ctx, target, d.Body, headers); err != nil {
		log.Error("notifications: republish failed, falling back to native requeue", "target", target, "err", err)
		// Last resort so the message isn't lost outright. The hot-loop risk
		// of a native requeue is preferable to silently dropping an order
		// confirmation because the broker briefly rejected our republish.
		if nackErr := d.Nack(false, true); nackErr != nil {
			log.Error("notifications: nack failed", "err", nackErr)
		}
		return
	}

	if target == rabbit.QueueNotificationsDLQ {
		log.Warn("notifications: max attempts exhausted, routed to DLQ", "attempt", attempt)
	} else {
		log.Info("notifications: telegram send failed, routed to retry queue", "attempt", attempt)
	}
	c.ack(d, log)
}

// deadLetter routes a delivery straight to the DLQ without going through the
// retry queue first — used for payloads that will never parse successfully,
// where a 30s retry delay only postpones an inevitable second failure.
func (c *Consumer) deadLetter(ctx context.Context, d amqp.Delivery) {
	headers := copyHeaders(d.Headers)
	headers[HeaderRetryCount] = int32(retryCount(d.Headers))
	if err := c.publish(ctx, rabbit.QueueNotificationsDLQ, d.Body, headers); err != nil {
		c.Logger.Error("notifications: publish to DLQ failed, falling back to native requeue", "err", err)
		_ = d.Nack(false, true)
		return
	}
	_ = d.Ack(false)
}

// publish sends body/headers to queue via the default exchange (""),
// routing key = queue name — exactly how the default exchange routes
// directly to a named queue, no binding required.
func (c *Consumer) publish(ctx context.Context, queue string, body []byte, headers amqp.Table) error {
	return c.Publisher.PublishWithContext(ctx, "", queue, false, false, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Headers:      headers,
		Body:         body,
	})
}

func copyHeaders(h amqp.Table) amqp.Table {
	out := amqp.Table{}
	for k, v := range h {
		out[k] = v
	}
	return out
}

// retryCount reads HeaderRetryCount off headers, defaulting to 0 when absent
// or of an unexpected type. RabbitMQ's field-table wire encoding round-trips
// integers through several concrete Go types depending on magnitude
// (int16/int32/int64); this normalizes all of them.
func retryCount(h amqp.Table) int {
	v, ok := h[HeaderRetryCount]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case int8:
		return int(n)
	case int16:
		return int(n)
	case int32:
		return int(n)
	case int64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}
