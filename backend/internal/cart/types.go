// Package cart is the Cart Module (docs/architecture.md, Level 3 —
// Components of Backend API): the customer's shopping cart, held entirely
// in Redis (the `cart` tag in docs/api/openapi.yaml). Per
// docs/architecture.md ("Корзина и кэш — в Redis"), cart is one of the two
// domains (alongside catalog's read cache) that deliberately treats Redis as
// more than a cache — here it is the sole system of record. Nothing in this
// package ever writes to PostgreSQL; see repo.go for the one read-only
// exception (live product data for pricing/stock checks).
package cart

import (
	"github.com/prog-time/tg-shop/backend/internal/media"
)

// ProductSnapshot is the live catalog data this package's business logic
// needs to price a line and enforce the stock ceiling: just the columns of
// `products` (migration 00004) actually read here, plus the product's
// primary image. See repo.go's doc comment for why this is its own
// narrow query rather than a call into catalog.Service.
type ProductSnapshot struct {
	ID       int64
	Name     string
	Price    string // numeric(12,2)::text — matches the Money wire format directly.
	Stock    int
	IsActive bool
	Image    *media.Record
}
