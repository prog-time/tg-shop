// Package outbox implements the relay half of the transactional outbox
// pattern (ADR-004; docs/architecture.md L3 "Outbox Module"): polling the
// `outbox` table for rows written by domain modules (orders, paymentmod...)
// in their own transactions, publishing each to RabbitMQ's domain_events
// exchange, and marking it published. This package never writes outbox
// rows itself — it only ever reads 'pending' rows and flips them to
// 'published'; writing them is the domain operation's job, inside its own
// transaction (see docs/architecture.md's Dynamic view).
package outbox

import (
	"context"
	"time"
)

// Row mirrors one `outbox` row (migration 00001) as read by the relay.
type Row struct {
	ID        int64
	EventType string
	Payload   []byte
	CreatedAt time.Time
}

// Store is the persistence contract Relay depends on. *Repo (see repo.go)
// is the production implementation backed by pgx; tests substitute an
// in-memory fake (see fake_store_test.go).
type Store interface {
	// FetchPending returns up to limit 'pending' rows ordered by
	// created_at ascending (oldest first) — matching outbox_pending_idx.
	FetchPending(ctx context.Context, limit int) ([]Row, error)
	// MarkPublished flips one row to status='published', published_at=now().
	MarkPublished(ctx context.Context, id int64) error
}
