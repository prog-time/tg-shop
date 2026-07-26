package rabbit

import (
	"fmt"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Topology names and settings. This is the first real queue topology in the
// codebase — future event types (payment.* for #9, catalog facet-rebuild
// events for #10) reuse ExchangeDomainEvents with their own routing key and
// their own consumer queue, rather than redesigning any of this.
const (
	// ExchangeDomainEvents is the single topic exchange every outbox row is
	// published to. Routing key = the row's own event_type (e.g.
	// "order.created"); a topic exchange lets more bindings be added later
	// without touching this declaration.
	ExchangeDomainEvents = "domain_events"

	// QueueNotifications is the main queue the notifications consumer reads
	// from, bound to ExchangeDomainEvents with RoutingKeyOrderCreated.
	QueueNotifications = "notifications"

	// QueueNotificationsRetry backs the delay-then-redeliver retry
	// mechanism (the standard dead-letter-TTL pattern, no RabbitMQ plugin
	// required): every message on this queue waits RetryTTL, then
	// dead-letters back to ExchangeDomainEvents with
	// RoutingKeyOrderCreated, re-landing in QueueNotifications
	// automatically. The consumer publishes here (rather than using AMQP's
	// native nack+requeue) specifically to get that delay — native requeue
	// would redeliver immediately in a hot loop with no backoff.
	QueueNotificationsRetry = "notifications.retry"

	// QueueNotificationsDLQ holds messages that exhausted MaxAttempts
	// (see internal/notifications.MaxAttempts). Its depth is the
	// "непустая DLQ" alert condition from docs/architecture.md's
	// Observability section, made observable via the already-planned
	// rabbitmq_prometheus plugin — no custom alerting infra is built here.
	QueueNotificationsDLQ = "notifications.dlq"

	// RoutingKeyOrderCreated is outbox.event_type for issue #8's event. The
	// relay uses each outbox row's own event_type as its routing key, and
	// this constant happens to be QueueNotifications' one binding key today.
	RoutingKeyOrderCreated = "order.created"

	// RetryTTL is notifications.retry's fixed x-message-ttl: how long a
	// failed message waits before automatically re-landing in
	// QueueNotifications for another delivery attempt.
	RetryTTL = 30 * time.Second
)

// DeclareTopology idempotently declares the exchange/queues/bindings this
// package's callers depend on. Safe to call on every worker startup —
// RabbitMQ's declare operations are no-ops when the target already exists
// with identical arguments, and only error on an incompatible redeclare.
//
// Kept here (AMQP plumbing only) rather than in internal/outbox or
// internal/notifications: per this package's existing doc comment, domain
// modules never publish here directly, and by the same logic they shouldn't
// own the wire topology either — both of those packages only depend on the
// named constants above.
func DeclareTopology(ch *amqp.Channel) error {
	if err := ch.ExchangeDeclare(ExchangeDomainEvents, amqp.ExchangeTopic, true, false, false, false, nil); err != nil {
		return fmt.Errorf("declare exchange %s: %w", ExchangeDomainEvents, err)
	}

	if _, err := ch.QueueDeclare(QueueNotifications, true, false, false, false, nil); err != nil {
		return fmt.Errorf("declare queue %s: %w", QueueNotifications, err)
	}
	if err := ch.QueueBind(QueueNotifications, RoutingKeyOrderCreated, ExchangeDomainEvents, false, nil); err != nil {
		return fmt.Errorf("bind queue %s to %s: %w", QueueNotifications, ExchangeDomainEvents, err)
	}

	retryArgs := amqp.Table{
		"x-message-ttl":             int32(RetryTTL / time.Millisecond),
		"x-dead-letter-exchange":    ExchangeDomainEvents,
		"x-dead-letter-routing-key": RoutingKeyOrderCreated,
	}
	if _, err := ch.QueueDeclare(QueueNotificationsRetry, true, false, false, false, retryArgs); err != nil {
		return fmt.Errorf("declare queue %s: %w", QueueNotificationsRetry, err)
	}

	if _, err := ch.QueueDeclare(QueueNotificationsDLQ, true, false, false, false, nil); err != nil {
		return fmt.Errorf("declare queue %s: %w", QueueNotificationsDLQ, err)
	}

	return nil
}
