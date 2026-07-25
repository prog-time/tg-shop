// Package catalog is the Catalog Module (docs/architecture.md, Level 3 —
// Components of Backend API): read-only storefront browsing of categories,
// products, and facet filters (the `catalog` tag in docs/api/openapi.yaml).
// Writing products/categories is a separate, not-yet-started admin task —
// this package has no write path.
package catalog

import (
	"encoding/json"
	"time"
)

// CategoryRecord mirrors a categories row (migration 00003). The schema has
// no `description` or `image` column yet — openapi.yaml flags both
// Category.description and Category.image as judgment-call additions beyond
// the current (indicative) docs/database.md ERD, so this package's DTO
// conversion always leaves them nil/omitted.
type CategoryRecord struct {
	ID        int64
	ParentID  *int64
	Name      string
	Slug      string
	Position  int
	IsActive  bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ProductImageRecord mirrors a product_images row joined with its media row.
type ProductImageRecord struct {
	Media    MediaRecord
	Position int
	Alt      *string
}

// ProductRecord mirrors a products row (migration 00004), plus its resolved
// images. Attributes is the raw `attributes` JSONB decoded one level: keys
// are field_definition_id (as decimal strings, since JSON object keys are
// always strings), values are still-raw JSON — see the field_definition's
// `type` to know how to decode each one further (service.go/dto.go do
// this). Like ProductRecord itself, the schema has no `description` column
// yet (same judgment-call-addition flag as Category.description).
type ProductRecord struct {
	ID         int64
	CategoryID int64
	Name       string
	Slug       string
	Price      string // numeric(12,2)::text — always "N.NN", matches the Money wire format directly.
	Stock      int
	IsActive   bool
	Attributes map[string]json.RawMessage
	Images     []ProductImageRecord
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ProductListRecord is the reduced projection ListProducts scans directly —
// mirrors ProductListItem's reduced shape, plus the raw Stock (in_stock is
// derived at the DTO layer: `stock > 0`).
type ProductListRecord struct {
	ID           int64
	CategoryID   int64
	Name         string
	Slug         string
	Price        string
	Stock        int
	PrimaryImage *MediaRecord
}

// FieldDefinitionRecord mirrors a field_definitions row (migration 00003).
type FieldDefinitionRecord struct {
	ID           int64
	CategoryID   int64
	DictionaryID *int64
	Code         string
	Label        string
	Type         string
	Position     int
	IsDeprecated bool
}

// DictionaryValueRecord mirrors a dictionary_values row, collapsed to what
// resolving an attribute or a facet needs: IsArchived is derived from
// archived_at IS NOT NULL (never exposed as a raw timestamp in these
// responses — the wire schemas only ever carry the boolean).
type DictionaryValueRecord struct {
	ID         int64
	Value      string
	IsArchived bool
}

// FacetValueRecord is one dictionary value's product count within a
// category's facets (GetCategoryFacets).
type FacetValueRecord struct {
	DictionaryValueID int64
	Value             string
	Count             int
}

// FacetRecord groups FacetValueRecords under the field they belong to.
type FacetRecord struct {
	FieldDefinitionID int64
	Code              string
	Label             string
	Type              string
	Values            []FacetValueRecord
}

// PriceRange is a category's active-product price bounds. Min/Max are
// pre-formatted Money strings ("N.NN"); see Repo.GetCategoryPriceRange for
// what happens when a category has no active products.
type PriceRange struct {
	Min string
	Max string
}

// CategoryFilter parametrizes ListCategories.
type CategoryFilter struct {
	// ParentID, when non-nil, restricts results to direct children of this
	// category. Ignored when RootOnly is true.
	ParentID *int64
	// RootOnly restricts results to categories with parent_id IS NULL — the
	// contract's `parent_id=null` (literal string) convention.
	RootOnly bool

	Page  int
	Limit int

	// SortField is "position" (default) or "name"; unrecognized values are
	// the caller's responsibility to normalize before calling (see
	// service.go — listCategories has no documented 400 response, so an
	// unrecognized sort token falls back to the default rather than
	// erroring).
	SortField string
	SortDesc  bool
}

// ProductFilter parametrizes ListProducts. Every field is optional/zero-safe
// except Page/Limit, which callers must already have normalized (see
// internal/httpx.NormalizePage/NormalizeLimit).
type ProductFilter struct {
	CategoryID *int64
	// Q is a free-text substring match against product name.
	Q *string
	// PriceGTE/PriceLTE are decimal strings already validated against the
	// contract's `^\d+(\.\d{1,2})?$` pattern (see service.go) — passed
	// through to SQL as ::numeric literals.
	PriceGTE *string
	PriceLTE *string
	// InStock, when non-nil and true, restricts to stock > 0. A non-nil
	// false is treated the same as nil (the contract only defines a
	// filtering behavior for `in_stock=true`; there is no documented
	// "explicitly include out-of-stock only" mode).
	InStock *bool
	// Facets maps field_definition_id -> the dictionary_value_ids to OR
	// together for that field; different keys are AND'd together. Built
	// from the repeated `facet=<field_definition_id>:<dictionary_value_id>`
	// query parameter (see service.go's parseFacetParams).
	Facets map[int64][]int64

	Page  int
	Limit int

	// SortField is one of "price", "name", "created_at" (validated in
	// service.go — listProducts documents a 400 response, so an
	// unrecognized sort token is rejected rather than silently defaulted).
	SortField string
	SortDesc  bool
}
