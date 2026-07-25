package cart

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/media"
)

// ProductStore is the read-only slice of catalog data this package's
// business logic depends on: a live snapshot (name/price/stock/is_active
// plus primary image) for a batch of product ids. *Repo (below) is the
// production implementation; tests substitute an in-memory fake (see
// fake_store_test.go).
//
// This is deliberately its own small query against `products`/
// `product_images` rather than a call into catalog.Service: routing through
// catalog would pull in that package's own Redis read-through cache and its
// full attribute/facet resolution — none of which cart needs — and would
// tangle two independent Redis-caching concerns (catalog's TTL'd read cache
// vs. cart's own durable-in-Redis state) together for no benefit. Every
// module in this codebase already owns the SQL it needs; the invariant
// docs/architecture.md protects is "catalog is the only *writer* of
// products/categories" (see that file's L3 rules) — a read-only query here
// doesn't touch it.
type ProductStore interface {
	GetProductSnapshots(ctx context.Context, ids []int64) (map[int64]ProductSnapshot, error)
}

// Repo is the pgx-backed persistence for the Cart Module's catalog reads.
// Cart's own state (the actual line items) lives in Redis exclusively (see
// service.go) — this Repo only ever reads `products`/`product_images`,
// never any cart data, and has no write methods at all.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo builds a Repo over an already-connected pool (api owns the pool's
// lifecycle; see cmd/api/main.go).
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

var _ ProductStore = (*Repo)(nil)

// GetProductSnapshots batch-resolves every id in ids to its current
// name/price/stock/is_active plus primary image in exactly two queries
// total, regardless of len(ids) — never one query per line, mirroring
// internal/catalog/repo.go's ListPrimaryImagesByProductIDs (same DISTINCT ON
// technique). An id missing from the returned map means "no such product at
// all"; Service treats that the same as "exists but inactive" (see
// service.go's snapshot method) since the contract's addCartItem/
// updateCartItem don't distinguish the two.
func (r *Repo) GetProductSnapshots(ctx context.Context, ids []int64) (map[int64]ProductSnapshot, error) {
	out := map[int64]ProductSnapshot{}
	if len(ids) == 0 {
		return out, nil
	}

	rows, err := r.pool.Query(ctx, `
		SELECT id, name, price::text, stock, is_active
		FROM products
		WHERE id = ANY($1)
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("query product snapshots: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var s ProductSnapshot
		if err := rows.Scan(&s.ID, &s.Name, &s.Price, &s.Stock, &s.IsActive); err != nil {
			return nil, fmt.Errorf("scan product snapshot: %w", err)
		}
		out[s.ID] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query product snapshots: %w", err)
	}

	imgRows, err := r.pool.Query(ctx, `
		SELECT DISTINCT ON (pi.product_id)
			pi.product_id, m.id, m.bucket, m.object_key, m.content_type, m.size, m.width, m.height, m.created_at
		FROM product_images pi
		JOIN media m ON m.id = pi.media_id
		WHERE pi.product_id = ANY($1)
		ORDER BY pi.product_id, pi.position, pi.id
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("query product primary images: %w", err)
	}
	defer imgRows.Close()

	for imgRows.Next() {
		var productID int64
		var img media.Record
		if err := imgRows.Scan(&productID, &img.ID, &img.Bucket, &img.ObjectKey, &img.ContentType, &img.SizeBytes, &img.Width, &img.Height, &img.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan product primary image: %w", err)
		}
		if s, ok := out[productID]; ok {
			s.Image = &img
			out[productID] = s
		}
	}
	if err := imgRows.Err(); err != nil {
		return nil, fmt.Errorf("query product primary images: %w", err)
	}

	return out, nil
}
