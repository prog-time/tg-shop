package notifications

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/migrations"
)

// TestRepo_Integration exercises Repo's actual SQL against a real PostgreSQL
// instance. Gated behind TEST_DATABASE_URL, same rationale and verification
// procedure as internal/media/repo_integration_test.go and the other
// repo_integration_test.go files in this codebase.
func TestRepo_Integration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping real-Postgres repository test (see doc comment)")
	}

	if err := postgres.Migrate(dsn, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)

	repo := NewRepo(pool)

	// notification_dispatches.outbox_id FK-references outbox(id) (migration
	// 00014), so seed a real outbox row first — ON DELETE CASCADE on the FK
	// cleans up the dispatch row automatically when this row is deleted.
	var outboxID int64
	if err := pool.QueryRow(ctx, `INSERT INTO outbox (event_type, payload) VALUES ('order.created', '{}'::jsonb) RETURNING id`).Scan(&outboxID); err != nil {
		t.Fatalf("seed outbox row: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM outbox WHERE id = $1`, outboxID); err != nil {
			t.Fatalf("cleanup outbox row: %v", err)
		}
	})

	t.Run("IsDispatchedFalseThenMarkThenTrue", func(t *testing.T) {
		exists, err := repo.IsDispatched(ctx, outboxID)
		if err != nil || exists {
			t.Fatalf("IsDispatched (before mark) = %v, %v, want false, nil", exists, err)
		}

		if err := repo.MarkDispatched(ctx, outboxID); err != nil {
			t.Fatalf("MarkDispatched: %v", err)
		}

		exists, err = repo.IsDispatched(ctx, outboxID)
		if err != nil || !exists {
			t.Fatalf("IsDispatched (after mark) = %v, %v, want true, nil", exists, err)
		}

		// ON CONFLICT (outbox_id) DO NOTHING: marking twice must not error —
		// this is the idempotency backstop the migration's comment
		// describes for the narrow, single-instance-only redelivery race.
		if err := repo.MarkDispatched(ctx, outboxID); err != nil {
			t.Fatalf("MarkDispatched (duplicate): %v", err)
		}
	})

	t.Run("IsDispatchedFalseForUnknownOutboxID", func(t *testing.T) {
		exists, err := repo.IsDispatched(ctx, -1)
		if err != nil || exists {
			t.Fatalf("IsDispatched(-1) = %v, %v, want false, nil", exists, err)
		}
	})
}
