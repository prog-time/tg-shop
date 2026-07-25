package cart

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/migrations"
)

// TestRepo_Integration exercises Repo.GetProductSnapshots' actual SQL
// against a real PostgreSQL instance. Gated behind TEST_DATABASE_URL, same
// rationale and verification procedure as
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

	categoryID := mustInsertCategory(t, ctx, pool, "Integration Cart Category", "integration-cart-category")
	t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM categories WHERE id = $1`, categoryID) })

	mediaID := mustInsertMedia(t, ctx, pool, "integration-bucket", "integration/cart-cover.jpg")
	t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM media WHERE id = $1`, mediaID) })

	activeID := mustInsertProduct(t, ctx, pool, categoryID, "Active Product", "integration-cart-active", "12.50", 7, true)
	t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM products WHERE id = $1`, activeID) })
	inactiveID := mustInsertProduct(t, ctx, pool, categoryID, "Inactive Product", "integration-cart-inactive", "5.00", 0, false)
	t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM products WHERE id = $1`, inactiveID) })

	mustExec(t, ctx, pool, `INSERT INTO product_images (product_id, media_id, position, alt) VALUES ($1, $2, 0, 'cover')`, activeID, mediaID)
	t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM product_images WHERE product_id = $1`, activeID) })

	snapshots, err := repo.GetProductSnapshots(ctx, []int64{activeID, inactiveID, 999999999})
	if err != nil {
		t.Fatalf("GetProductSnapshots: %v", err)
	}

	active, ok := snapshots[activeID]
	if !ok {
		t.Fatalf("expected a snapshot for the active product, got %+v", snapshots)
	}
	if active.Name != "Active Product" || active.Price != "12.50" || active.Stock != 7 || !active.IsActive {
		t.Fatalf("unexpected active snapshot: %+v", active)
	}
	if active.Image == nil || active.Image.ID != mediaID {
		t.Fatalf("expected the primary image to be attached, got %+v", active.Image)
	}

	inactive, ok := snapshots[inactiveID]
	if !ok || inactive.IsActive {
		t.Fatalf("expected a snapshot for the inactive product with IsActive=false, got ok=%v %+v", ok, inactive)
	}
	if inactive.Image != nil {
		t.Fatalf("expected no primary image for the inactive product, got %+v", inactive.Image)
	}

	if _, ok := snapshots[999999999]; ok {
		t.Fatalf("expected no entry for a nonexistent product id")
	}
}

func mustInsertCategory(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name, slug string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO categories (parent_id, name, slug, position, is_active)
		VALUES (NULL, $1, $2, 1, true)
		RETURNING id
	`, name, slug).Scan(&id)
	if err != nil {
		t.Fatalf("insert category: %v", err)
	}
	return id
}

func mustInsertMedia(t *testing.T, ctx context.Context, pool *pgxpool.Pool, bucket, objectKey string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO media (bucket, object_key, content_type, size)
		VALUES ($1, $2, 'image/jpeg', 12345)
		RETURNING id
	`, bucket, objectKey).Scan(&id)
	if err != nil {
		t.Fatalf("insert media: %v", err)
	}
	return id
}

func mustInsertProduct(t *testing.T, ctx context.Context, pool *pgxpool.Pool, categoryID int64, name, slug, price string, stock int, isActive bool) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO products (category_id, name, slug, price, stock, attributes, is_active)
		VALUES ($1, $2, $3, $4, $5, '{}'::jsonb, $6)
		RETURNING id
	`, categoryID, name, slug, price, stock, isActive).Scan(&id)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	return id
}

func mustExec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("cleanup exec %q: %v", sql, err)
	}
}
