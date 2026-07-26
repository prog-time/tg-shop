package delivery

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/migrations"
)

// TestRepo_Integration exercises Repo's actual SQL against a real PostgreSQL
// instance, mirroring internal/auth's repo_integration_test.go pattern: gated
// behind TEST_DATABASE_URL, run against a throwaway postgres:17-alpine
// container.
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

	t.Run("ListActive_ExcludesInactive", func(t *testing.T) {
		var activeID, inactiveID int64
		err := pool.QueryRow(ctx, `
			INSERT INTO delivery_methods (name, code, price, config, is_active)
			VALUES ('Integration Standard', 'integration-standard', 300.00, '{"free_from":"1000.00"}'::jsonb, true)
			RETURNING id
		`).Scan(&activeID)
		if err != nil {
			t.Fatalf("insert active method: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM delivery_methods WHERE id = $1`, activeID) })

		err = pool.QueryRow(ctx, `
			INSERT INTO delivery_methods (name, code, price, is_active)
			VALUES ('Integration Retired', 'integration-retired', 100.00, false)
			RETURNING id
		`).Scan(&inactiveID)
		if err != nil {
			t.Fatalf("insert inactive method: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM delivery_methods WHERE id = $1`, inactiveID) })

		found, err := repo.GetActiveByID(ctx, activeID)
		if err != nil {
			t.Fatalf("GetActiveByID (active): %v", err)
		}
		if found.Name != "Integration Standard" || found.Price != "300.00" {
			t.Fatalf("unexpected method: %+v", found)
		}

		if _, err := repo.GetActiveByID(ctx, inactiveID); err != ErrNotFound {
			t.Fatalf("GetActiveByID (inactive): err = %v, want ErrNotFound", err)
		}

		items, _, err := repo.ListActive(ctx, Filter{Page: 1, Limit: 100})
		if err != nil {
			t.Fatalf("ListActive: %v", err)
		}
		for _, it := range items {
			if it.ID == inactiveID {
				t.Fatalf("ListActive must not include inactive method %d", inactiveID)
			}
		}
		var sawActive bool
		for _, it := range items {
			if it.ID == activeID {
				sawActive = true
			}
		}
		if !sawActive {
			t.Fatalf("ListActive did not include the active method %d", activeID)
		}
	})

	t.Run("GetActiveByID_MissingReturnsErrNotFound", func(t *testing.T) {
		if _, err := repo.GetActiveByID(ctx, -1); err != ErrNotFound {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})
}

func mustExec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("cleanup exec %q: %v", sql, err)
	}
}
