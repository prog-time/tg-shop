package media

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/migrations"
)

// TestRepo_Integration exercises Repo's actual SQL against a real
// PostgreSQL instance. Gated behind TEST_DATABASE_URL, same rationale and
// verification procedure as internal/auth/repo_integration_test.go and
// internal/catalog/repo_integration_test.go: spin up a throwaway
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

	t.Run("InsertGetRoundTrip", func(t *testing.T) {
		width := 640
		rec, err := repo.InsertMedia(ctx, InsertMediaParams{
			Bucket: "integration-bucket", ObjectKey: "integration/round-trip.jpg",
			ContentType: "image/jpeg", SizeBytes: 12345, Width: &width,
		})
		if err != nil {
			t.Fatalf("InsertMedia: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM media WHERE id = $1`, rec.ID) })

		if rec.ID == 0 || rec.CreatedAt.IsZero() {
			t.Fatalf("expected a DB-generated id/created_at, got %+v", rec)
		}

		got, err := repo.GetMediaByID(ctx, rec.ID)
		if err != nil {
			t.Fatalf("GetMediaByID: %v", err)
		}
		if got.ObjectKey != "integration/round-trip.jpg" || got.Width == nil || *got.Width != 640 {
			t.Fatalf("unexpected media: %+v", got)
		}

		if _, err := repo.GetMediaByID(ctx, -1); !errors.Is(err, ErrNotFound) {
			t.Fatalf("GetMediaByID(missing): err = %v, want ErrNotFound", err)
		}
	})

	t.Run("ObjectKeyExistsAndUniqueConstraint", func(t *testing.T) {
		rec, err := repo.InsertMedia(ctx, InsertMediaParams{
			Bucket: "integration-bucket", ObjectKey: "integration/unique-check.jpg",
			ContentType: "image/png", SizeBytes: 10,
		})
		if err != nil {
			t.Fatalf("InsertMedia: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM media WHERE id = $1`, rec.ID) })

		exists, err := repo.ObjectKeyExists(ctx, "integration/unique-check.jpg")
		if err != nil || !exists {
			t.Fatalf("ObjectKeyExists: exists=%v err=%v, want true/nil", exists, err)
		}

		missing, err := repo.ObjectKeyExists(ctx, "integration/does-not-exist.jpg")
		if err != nil || missing {
			t.Fatalf("ObjectKeyExists(missing): exists=%v err=%v, want false/nil", missing, err)
		}

		// migration 00004's unique index on object_key is the enforcement
		// backstop for a race Service pre-checks around — verify it still
		// translates to ErrAlreadyExists here, not a raw pg error.
		if _, err := repo.InsertMedia(ctx, InsertMediaParams{
			Bucket: "integration-bucket", ObjectKey: "integration/unique-check.jpg", ContentType: "image/png", SizeBytes: 10,
		}); !errors.Is(err, ErrAlreadyExists) {
			t.Fatalf("InsertMedia (duplicate object_key): err = %v, want ErrAlreadyExists", err)
		}
	})
}

func mustExec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("cleanup exec %q: %v", sql, err)
	}
}
