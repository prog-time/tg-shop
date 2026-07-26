package notifications

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Repo is the pgx-backed persistence for the idempotency marker table
// (migration 00014). Per ADR-005/the project's no-ORM rule, it is
// hand-written SQL over pgxpool.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo builds a Repo over an already-connected pool (worker owns the
// pool's lifecycle; see cmd/worker/main.go).
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

var _ DispatchStore = (*Repo)(nil)

// IsDispatched reports whether outboxID has already been recorded as sent.
func (r *Repo) IsDispatched(ctx context.Context, outboxID int64) (bool, error) {
	var exists bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM notification_dispatches WHERE outbox_id = $1)`, outboxID).Scan(&exists); err != nil {
		return false, fmt.Errorf("check notification dispatch for outbox_id %d: %w", outboxID, err)
	}
	return exists, nil
}

// MarkDispatched records outboxID as dispatched. ON CONFLICT DO NOTHING
// makes a duplicate call (two near-simultaneous redeliveries both passing
// the IsDispatched check before either inserts — the narrow,
// single-instance-only race the migration's own comment calls out) a no-op
// rather than an error.
func (r *Repo) MarkDispatched(ctx context.Context, outboxID int64) error {
	if _, err := r.pool.Exec(ctx, `INSERT INTO notification_dispatches (outbox_id) VALUES ($1) ON CONFLICT (outbox_id) DO NOTHING`, outboxID); err != nil {
		return fmt.Errorf("mark notification dispatched for outbox_id %d: %w", outboxID, err)
	}
	return nil
}
