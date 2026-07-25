package content

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/migrations"
)

// TestRepo_Integration exercises every Repo method's actual SQL against a
// real PostgreSQL instance. Gated behind TEST_DATABASE_URL, same rationale
// and verification procedure as internal/auth and internal/catalog's own
// repo_integration_test.go.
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

	t.Run("ListGetRoundTrip_DraftsAndScheduledExcluded", func(t *testing.T) {
		mediaID := mustInsertMedia(t, ctx, pool, "integration-content-bucket", "integration/cover.jpg")
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM media WHERE id = $1`, mediaID) })

		past := time.Now().Add(-time.Hour)
		publishedID := mustInsertPost(t, ctx, pool, "Integration Published", "integration-published", "body", &mediaID, &past)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM posts WHERE id = $1`, publishedID) })

		draftID := mustInsertPost(t, ctx, pool, "Integration Draft", "integration-draft", "body", nil, nil)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM posts WHERE id = $1`, draftID) })

		future := time.Now().Add(time.Hour)
		scheduledID := mustInsertPost(t, ctx, pool, "Integration Scheduled", "integration-scheduled", "body", nil, &future)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM posts WHERE id = $1`, scheduledID) })

		posts, total, err := repo.ListPosts(ctx, PostFilter{Page: 1, Limit: 100, SortDesc: true})
		if err != nil {
			t.Fatalf("ListPosts: %v", err)
		}
		var found bool
		for _, p := range posts {
			if p.ID == draftID || p.ID == scheduledID {
				t.Fatalf("draft/scheduled posts must never be listed, got %+v", p)
			}
			if p.ID == publishedID {
				found = true
				if p.CoverImage == nil || p.CoverImage.ID != mediaID {
					t.Fatalf("expected the published post's cover image to be resolved, got %+v", p.CoverImage)
				}
			}
		}
		if !found {
			t.Fatalf("expected the published post among %d/%d results", len(posts), total)
		}

		byID, err := repo.GetPostByIDOrSlug(ctx, "integration-published")
		if err != nil {
			t.Fatalf("GetPostByIDOrSlug (slug): %v", err)
		}
		if byID.ID != publishedID {
			t.Fatalf("unexpected post by slug: %+v", byID)
		}

		if _, err := repo.GetPostByIDOrSlug(ctx, "integration-draft"); err != ErrNotFound {
			t.Fatalf("GetPostByIDOrSlug for a draft: err = %v, want ErrNotFound", err)
		}
		if _, err := repo.GetPostByIDOrSlug(ctx, "integration-scheduled"); err != ErrNotFound {
			t.Fatalf("GetPostByIDOrSlug for a scheduled (future) post: err = %v, want ErrNotFound", err)
		}
		if _, err := repo.GetPostByIDOrSlug(ctx, "no-such-slug"); err != ErrNotFound {
			t.Fatalf("GetPostByIDOrSlug for a missing slug: err = %v, want ErrNotFound", err)
		}
	})

	t.Run("PostWithoutCoverImage", func(t *testing.T) {
		past := time.Now().Add(-time.Hour)
		id := mustInsertPost(t, ctx, pool, "Integration No Cover", "integration-no-cover", "body", nil, &past)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM posts WHERE id = $1`, id) })

		p, err := repo.GetPostByIDOrSlug(ctx, "integration-no-cover")
		if err != nil {
			t.Fatalf("GetPostByIDOrSlug: %v", err)
		}
		if p.CoverImage != nil {
			t.Fatalf("expected a nil cover image, got %+v", p.CoverImage)
		}
	})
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

func mustInsertPost(t *testing.T, ctx context.Context, pool *pgxpool.Pool, title, slug, body string, coverMediaID *int64, publishedAt *time.Time) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO posts (title, slug, body, cover_media_id, published_at)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id
	`, title, slug, body, coverMediaID, publishedAt).Scan(&id)
	if err != nil {
		t.Fatalf("insert post: %v", err)
	}
	return id
}

func mustExec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("cleanup exec %q: %v", sql, err)
	}
}
