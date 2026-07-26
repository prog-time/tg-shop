package outbox

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/migrations"
)

// TestRepo_Integration exercises Repo's actual SQL against a real PostgreSQL
// instance. Gated behind TEST_DATABASE_URL, same rationale and verification
// procedure as internal/media/repo_integration_test.go and the other
// repo_integration_test.go files in this codebase: spin up a throwaway
// postgres:17-alpine container on a free port, point TEST_DATABASE_URL at
// it, `go test`, then tear it down.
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

	t.Run("FetchPendingOrderedThenMarkPublishedExcludesIt", func(t *testing.T) {
		var id1, id2 int64
		if err := pool.QueryRow(ctx, `INSERT INTO outbox (event_type, payload) VALUES ($1, $2::jsonb) RETURNING id`,
			"order.created", `{"outbox_id":1}`).Scan(&id1); err != nil {
			t.Fatalf("seed outbox row 1: %v", err)
		}
		time.Sleep(time.Millisecond) // ensure a distinct created_at ordering
		if err := pool.QueryRow(ctx, `INSERT INTO outbox (event_type, payload) VALUES ($1, $2::jsonb) RETURNING id`,
			"order.created", `{"outbox_id":2}`).Scan(&id2); err != nil {
			t.Fatalf("seed outbox row 2: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM outbox WHERE id IN ($1, $2)`, id1, id2) })

		rows, err := repo.FetchPending(ctx, 10)
		if err != nil {
			t.Fatalf("FetchPending: %v", err)
		}
		found := map[int64]int{}
		for i, r := range rows {
			found[r.ID] = i
		}
		if _, ok := found[id1]; !ok {
			t.Fatalf("FetchPending missing seeded row %d: %+v", id1, rows)
		}
		if _, ok := found[id2]; !ok {
			t.Fatalf("FetchPending missing seeded row %d: %+v", id2, rows)
		}
		if found[id1] >= found[id2] {
			t.Fatalf("FetchPending order: row %d (older) must come before row %d, got positions %v", id1, id2, found)
		}

		if err := repo.MarkPublished(ctx, id1); err != nil {
			t.Fatalf("MarkPublished: %v", err)
		}

		var status string
		var publishedAt *time.Time
		if err := pool.QueryRow(ctx, `SELECT status, published_at FROM outbox WHERE id = $1`, id1).Scan(&status, &publishedAt); err != nil {
			t.Fatalf("verify published row: %v", err)
		}
		if status != "published" || publishedAt == nil {
			t.Fatalf("row %d: status=%q published_at=%v, want published/non-nil", id1, status, publishedAt)
		}

		rowsAfter, err := repo.FetchPending(ctx, 10)
		if err != nil {
			t.Fatalf("FetchPending (after mark): %v", err)
		}
		for _, r := range rowsAfter {
			if r.ID == id1 {
				t.Fatalf("FetchPending returned already-published row %d", id1)
			}
		}
	})
}

func mustExec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("cleanup exec %q: %v", sql, err)
	}
}
