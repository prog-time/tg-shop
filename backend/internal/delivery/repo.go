package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned for both "no such delivery method" and "the
// method exists but is_active = false" — Quote and ListActive never need to
// distinguish the two (an inactive method is not selectable either way),
// matching cart.ErrProductNotFound's identical collapsing discipline.
var ErrNotFound = errors.New("delivery: not found")

// Store is the persistence contract Service depends on. *Repo is the
// production implementation backed by pgx; tests substitute an in-memory
// fake so business-logic coverage (the free-over-threshold rule, pagination)
// doesn't require a live database.
type Store interface {
	ListActive(ctx context.Context, f Filter) ([]MethodRecord, int, error)
	GetActiveByID(ctx context.Context, id int64) (*MethodRecord, error)
}

// Repo is the pgx-backed persistence for the Delivery Module. Per ADR-005/
// the project's no-ORM rule, it is hand-written SQL over pgxpool. This
// package has no write methods — managing delivery_methods is a separate,
// not-yet-started admin task.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo builds a Repo over an already-connected pool (api owns the pool's
// lifecycle; see cmd/api/main.go).
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

var _ Store = (*Repo)(nil)

const methodSelectCols = `id, code, name, price::text, config, is_active`

func scanMethod(row pgx.Row) (*MethodRecord, error) {
	var m MethodRecord
	if err := row.Scan(&m.ID, &m.Code, &m.Name, &m.Price, &m.Config, &m.IsActive); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan delivery method: %w", err)
	}
	return &m, nil
}

// ListActive returns active delivery methods, plus the total count (ignoring
// Page/Limit) for pagination meta.
func (r *Repo) ListActive(ctx context.Context, f Filter) ([]MethodRecord, int, error) {
	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM delivery_methods WHERE is_active = true`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count delivery methods: %w", err)
	}

	rows, err := r.pool.Query(ctx, `
		SELECT `+methodSelectCols+`
		FROM delivery_methods
		WHERE is_active = true
		ORDER BY id
		LIMIT $1 OFFSET $2
	`, f.Limit, offset(f.Page, f.Limit))
	if err != nil {
		return nil, 0, fmt.Errorf("list delivery methods: %w", err)
	}
	defer rows.Close()

	items := []MethodRecord{}
	for rows.Next() {
		m, err := scanMethod(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list delivery methods: %w", err)
	}
	return items, total, nil
}

// GetActiveByID looks up one delivery method by id, returning ErrNotFound if
// it doesn't exist or isn't active (see that error's doc comment).
func (r *Repo) GetActiveByID(ctx context.Context, id int64) (*MethodRecord, error) {
	row := r.pool.QueryRow(ctx, `
		SELECT `+methodSelectCols+`
		FROM delivery_methods
		WHERE id = $1 AND is_active = true
	`, id)
	return scanMethod(row)
}

func offset(page, limit int) int {
	if page < 1 {
		page = 1
	}
	return (page - 1) * limit
}
