package content

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/catalog"
)

// ErrNotFound is returned by repository lookups that find no matching row
// (or a row that exists but is a draft — the storefront never distinguishes
// "doesn't exist" from "not published", matching catalog.ErrNotFound's same
// discipline for is_active).
var ErrNotFound = errors.New("content: not found")

// Store is the persistence contract Service depends on. *Repo is the
// production implementation backed by pgx; tests substitute an in-memory
// fake so business-logic coverage doesn't require a live database.
type Store interface {
	ListPosts(ctx context.Context, f PostFilter) ([]PostRecord, int, error)
	GetPostByIDOrSlug(ctx context.Context, idOrSlug string) (*PostRecord, error)
}

// Repo is the pgx-backed persistence for the Content Module. Per ADR-005/the
// project's no-ORM rule, it is hand-written SQL over pgxpool. This package
// has no write methods — writing posts is a separate, not-yet-started admin
// task.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo builds a Repo over an already-connected pool (api owns the pool's
// lifecycle; see cmd/api/main.go).
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

var _ Store = (*Repo)(nil)

const postSelectCols = `
	p.id, p.title, p.slug, p.body, p.published_at, p.created_at, p.updated_at,
	m.id, m.bucket, m.object_key, m.content_type, m.size, m.width, m.height, m.created_at
`

// scanPost scans one row shaped by postSelectCols. The media.* columns are
// nullable (LEFT JOIN, since cover_media_id may be NULL) — a nil mediaID
// means no cover image.
func scanPost(row pgx.Row) (*PostRecord, error) {
	var p PostRecord
	var mediaID *int64
	var bucket, objectKey, contentType *string
	var size *int64
	var width, height *int
	var mediaCreatedAt *time.Time

	if err := row.Scan(
		&p.ID, &p.Title, &p.Slug, &p.Body, &p.PublishedAt, &p.CreatedAt, &p.UpdatedAt,
		&mediaID, &bucket, &objectKey, &contentType, &size, &width, &height, &mediaCreatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan post: %w", err)
	}

	if mediaID != nil {
		p.CoverImage = &catalog.MediaRecord{
			ID:          *mediaID,
			Bucket:      derefStr(bucket),
			ObjectKey:   derefStr(objectKey),
			ContentType: derefStr(contentType),
			SizeBytes:   derefInt64(size),
			Width:       width,
			Height:      height,
		}
		if mediaCreatedAt != nil {
			p.CoverImage.CreatedAt = *mediaCreatedAt
		}
	}

	return &p, nil
}

// ListPosts returns published posts matching f, plus the total count
// (ignoring Page/Limit) for pagination meta. Only published_at IS NOT NULL
// AND published_at <= now() rows are ever visible here — drafts and
// scheduled-but-not-yet-live posts never reach the storefront, matching the
// contract's "GET /posts never returns drafts" note on Post.published_at.
func (r *Repo) ListPosts(ctx context.Context, f PostFilter) ([]PostRecord, int, error) {
	const where = `p.published_at IS NOT NULL AND p.published_at <= now()`

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM posts p WHERE `+where).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count posts: %w", err)
	}

	dir := "DESC"
	if !f.SortDesc {
		dir = "ASC"
	}

	query := fmt.Sprintf(`
		SELECT %s
		FROM posts p
		LEFT JOIN media m ON m.id = p.cover_media_id
		WHERE %s
		ORDER BY p.published_at %s, p.id
		LIMIT $1 OFFSET $2
	`, postSelectCols, where, dir)

	rows, err := r.pool.Query(ctx, query, f.Limit, offset(f.Page, f.Limit))
	if err != nil {
		return nil, 0, fmt.Errorf("list posts: %w", err)
	}
	defer rows.Close()

	items := []PostRecord{}
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list posts: %w", err)
	}
	return items, total, nil
}

// GetPostByIDOrSlug looks up one published post (by id if idOrSlug parses as
// an integer, by slug otherwise) with its cover image resolved.
func (r *Repo) GetPostByIDOrSlug(ctx context.Context, idOrSlug string) (*PostRecord, error) {
	column := "slug"
	arg := any(idOrSlug)
	if id, err := strconv.ParseInt(idOrSlug, 10, 64); err == nil {
		column = "id"
		arg = id
	}

	query := fmt.Sprintf(`
		SELECT %s
		FROM posts p
		LEFT JOIN media m ON m.id = p.cover_media_id
		WHERE p.published_at IS NOT NULL AND p.published_at <= now() AND p.%s = $1
	`, postSelectCols, column)

	row := r.pool.QueryRow(ctx, query, arg)
	return scanPost(row)
}

func offset(page, limit int) int {
	if page < 1 {
		page = 1
	}
	return (page - 1) * limit
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func derefInt64(i *int64) int64 {
	if i == nil {
		return 0
	}
	return *i
}
