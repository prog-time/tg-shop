package media

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned by repository lookups that find no matching row.
var ErrNotFound = errors.New("media: not found")

// ErrAlreadyExists is returned by InsertMedia when object_key is already
// registered as a `media` row. The unique index on media.object_key
// (migration 00004) is the enforcement backstop for a race between two
// concurrent confirms of the same object_key; Service.ConfirmMedia checks
// first via ObjectKeyExists so the common case gets a clean 409 without ever
// reaching this path (see service.go).
var ErrAlreadyExists = errors.New("media: object_key already registered")

// Store is the persistence contract Service depends on. *Repo (below) is
// the production implementation backed by pgx; tests substitute an
// in-memory fake (see fake_store_test.go).
type Store interface {
	ObjectKeyExists(ctx context.Context, objectKey string) (bool, error)
	InsertMedia(ctx context.Context, p InsertMediaParams) (*Record, error)
	GetMediaByID(ctx context.Context, id int64) (*Record, error)
}

// InsertMediaParams is InsertMedia's input — deliberately not Record itself,
// since ID/CreatedAt are DB-generated and never supplied by a caller.
type InsertMediaParams struct {
	Bucket      string
	ObjectKey   string
	ContentType string
	SizeBytes   int64
	Width       *int
	Height      *int
}

// Repo is the pgx-backed persistence for the Media Module. Per ADR-005/the
// project's no-ORM rule, it is hand-written SQL over pgxpool — no query
// builder, no generated repository.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo builds a Repo over an already-connected pool (api owns the pool's
// lifecycle; see cmd/api/main.go).
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

var _ Store = (*Repo)(nil)

const mediaSelectCols = `id, bucket, object_key, content_type, size, width, height, created_at`

func scanMedia(row pgx.Row) (*Record, error) {
	var m Record
	if err := row.Scan(&m.ID, &m.Bucket, &m.ObjectKey, &m.ContentType, &m.SizeBytes, &m.Width, &m.Height, &m.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan media: %w", err)
	}
	return &m, nil
}

// ObjectKeyExists reports whether objectKey is already registered as a
// `media` row — used by Service.ConfirmMedia for a clean, pre-checked 409
// before ever attempting the insert.
func (r *Repo) ObjectKeyExists(ctx context.Context, objectKey string) (bool, error) {
	var exists bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM media WHERE object_key = $1)`, objectKey).Scan(&exists); err != nil {
		return false, fmt.Errorf("check object_key existence: %w", err)
	}
	return exists, nil
}

// InsertMedia registers a confirmed upload. A unique-violation on
// object_key (migration 00004's media_object_key_key index) is translated
// to ErrAlreadyExists rather than surfaced as a raw constraint error — the
// backstop for a race the pre-check in ConfirmMedia didn't catch.
func (r *Repo) InsertMedia(ctx context.Context, p InsertMediaParams) (*Record, error) {
	row := r.pool.QueryRow(ctx, `
		INSERT INTO media (bucket, object_key, content_type, size, width, height)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+mediaSelectCols+`
	`, p.Bucket, p.ObjectKey, p.ContentType, p.SizeBytes, p.Width, p.Height)

	m, err := scanMedia(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrAlreadyExists
		}
		return nil, err
	}
	return m, nil
}

// GetMediaByID looks up one media row by id.
func (r *Repo) GetMediaByID(ctx context.Context, id int64) (*Record, error) {
	row := r.pool.QueryRow(ctx, `SELECT `+mediaSelectCols+` FROM media WHERE id = $1`, id)
	return scanMedia(row)
}
