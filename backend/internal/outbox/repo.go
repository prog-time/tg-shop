package outbox

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Repo is the pgx-backed persistence for the Outbox Module's relay side. Per
// ADR-005/the project's no-ORM rule, it is hand-written SQL over pgxpool.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo builds a Repo over an already-connected pool (worker owns the
// pool's lifecycle; see cmd/worker/main.go).
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

var _ Store = (*Repo)(nil)

// FetchPending selects up to limit 'pending' rows, oldest first — the exact
// access pattern outbox_pending_idx (migration 00001) is built for.
func (r *Repo) FetchPending(ctx context.Context, limit int) ([]Row, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, event_type, payload, created_at
		FROM outbox
		WHERE status = 'pending'
		ORDER BY created_at
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("query pending outbox rows: %w", err)
	}
	defer rows.Close()

	var out []Row
	for rows.Next() {
		var row Row
		if err := rows.Scan(&row.ID, &row.EventType, &row.Payload, &row.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan outbox row: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query pending outbox rows: %w", err)
	}
	return out, nil
}

// MarkPublished flips one row to status='published'. Called immediately
// after that row's own successful publish (see Relay.PollOnce) — never
// batched at the end — so a mid-batch crash never leaves an already-
// published row still marked 'pending', which would double-publish it.
func (r *Repo) MarkPublished(ctx context.Context, id int64) error {
	if _, err := r.pool.Exec(ctx, `UPDATE outbox SET status = 'published', published_at = now() WHERE id = $1`, id); err != nil {
		return fmt.Errorf("mark outbox row %d published: %w", id, err)
	}
	return nil
}
