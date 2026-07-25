package catalog

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
)

// fakeStore is an in-memory Store used by service_test.go and
// handlers_test.go so business-logic and HTTP-layer coverage doesn't require
// a live Postgres connection. It replicates the filtering/sorting/pagination
// semantics of Repo's actual SQL closely enough for those tests; the SQL
// itself is exercised for real separately (see repo_integration_test.go),
// following internal/auth's pattern (fakeStore there, exact same rationale).
type fakeStore struct {
	categories []CategoryRecord
	// products is the authoritative full-record store (mirrors the products
	// table plus resolved images): both ListProducts (reduced projection)
	// and GetProductByIDOrSlug (full) are derived from it, the same way
	// Repo's two methods both read from the same underlying table.
	products []ProductRecord

	fieldDefsByCategory  map[int64][]FieldDefinitionRecord
	dictValuesByID       map[int64]DictionaryValueRecord
	facetsByCategory     map[int64][]FacetRecord
	priceRangeByCategory map[int64]PriceRange
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		fieldDefsByCategory:  map[int64][]FieldDefinitionRecord{},
		dictValuesByID:       map[int64]DictionaryValueRecord{},
		facetsByCategory:     map[int64][]FacetRecord{},
		priceRangeByCategory: map[int64]PriceRange{},
	}
}

var _ Store = (*fakeStore)(nil)

// --- categories ----------------------------------------------------------

func (f *fakeStore) ListCategories(_ context.Context, filt CategoryFilter) ([]CategoryRecord, int, error) {
	var matched []CategoryRecord
	for _, c := range f.categories {
		if !c.IsActive {
			continue
		}
		switch {
		case filt.RootOnly:
			if c.ParentID != nil {
				continue
			}
		case filt.ParentID != nil:
			if c.ParentID == nil || *c.ParentID != *filt.ParentID {
				continue
			}
		}
		matched = append(matched, c)
	}

	sort.SliceStable(matched, func(i, j int) bool {
		return lessCategory(matched[i], matched[j], filt.SortField, filt.SortDesc)
	})

	total := len(matched)
	return paginate(matched, filt.Page, filt.Limit), total, nil
}

func lessCategory(a, b CategoryRecord, field string, desc bool) bool {
	var less bool
	switch field {
	case "name":
		if a.Name != b.Name {
			less = a.Name < b.Name
		} else {
			return a.ID < b.ID
		}
	default:
		if a.Position != b.Position {
			less = a.Position < b.Position
		} else {
			return a.ID < b.ID
		}
	}
	if desc {
		return !less
	}
	return less
}

func (f *fakeStore) GetCategoryByIDOrSlug(_ context.Context, idOrSlug string) (*CategoryRecord, error) {
	for _, c := range f.categories {
		if !c.IsActive {
			continue
		}
		if id, err := strconv.ParseInt(idOrSlug, 10, 64); err == nil {
			if c.ID == id {
				cp := c
				return &cp, nil
			}
			continue
		}
		if c.Slug == idOrSlug {
			cp := c
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (f *fakeStore) GetCategoryPriceRange(_ context.Context, categoryID int64) (PriceRange, error) {
	if pr, ok := f.priceRangeByCategory[categoryID]; ok {
		return pr, nil
	}
	return PriceRange{Min: "0.00", Max: "0.00"}, nil
}

func (f *fakeStore) GetCategoryFacets(_ context.Context, categoryID int64) ([]FacetRecord, error) {
	return f.facetsByCategory[categoryID], nil
}

// --- products --------------------------------------------------------------

func (f *fakeStore) ListProducts(_ context.Context, filt ProductFilter) ([]ProductListRecord, int, error) {
	var matched []ProductRecord
	for _, p := range f.products {
		if !p.IsActive {
			continue
		}
		if filt.CategoryID != nil && p.CategoryID != *filt.CategoryID {
			continue
		}
		if filt.Q != nil && *filt.Q != "" && !containsFold(p.Name, *filt.Q) {
			continue
		}
		if filt.PriceGTE != nil && parsePrice(p.Price) < parsePrice(*filt.PriceGTE) {
			continue
		}
		if filt.PriceLTE != nil && parsePrice(p.Price) > parsePrice(*filt.PriceLTE) {
			continue
		}
		if filt.InStock != nil && *filt.InStock && p.Stock <= 0 {
			continue
		}
		if !matchesFacets(p, filt.Facets) {
			continue
		}
		matched = append(matched, p)
	}

	sort.SliceStable(matched, func(i, j int) bool {
		return lessProduct(matched[i], matched[j], filt.SortField, filt.SortDesc)
	})

	total := len(matched)
	page := paginate(matched, filt.Page, filt.Limit)

	items := make([]ProductListRecord, 0, len(page))
	for _, p := range page {
		items = append(items, ProductListRecord{
			ID: p.ID, CategoryID: p.CategoryID, Name: p.Name, Slug: p.Slug,
			Price: p.Price, Stock: p.Stock,
		})
	}
	return items, total, nil
}

// matchesFacets checks that, for every field_definition_id in wanted, p
// carries at least one of the requested dictionary_value_ids (OR within a
// field, AND across fields) — the same semantics as repo.go's
// buildProductWhere EXISTS clauses, computed here against the product's raw
// attributes instead of a product_facets join.
func matchesFacets(p ProductRecord, wanted map[int64][]int64) bool {
	for fieldID, values := range wanted {
		raw, ok := p.Attributes[strconv.FormatInt(fieldID, 10)]
		if !ok {
			return false
		}
		var ids []int64
		if err := json.Unmarshal(raw, &ids); err != nil {
			return false
		}
		if !anyIntersect(ids, values) {
			return false
		}
	}
	return true
}

func anyIntersect(a, b []int64) bool {
	set := make(map[int64]struct{}, len(a))
	for _, v := range a {
		set[v] = struct{}{}
	}
	for _, v := range b {
		if _, ok := set[v]; ok {
			return true
		}
	}
	return false
}

func lessProduct(a, b ProductRecord, field string, desc bool) bool {
	var less bool
	switch field {
	case "price":
		pa, pb := parsePrice(a.Price), parsePrice(b.Price)
		if pa != pb {
			less = pa < pb
		} else {
			return a.ID < b.ID
		}
	case "name":
		if a.Name != b.Name {
			less = a.Name < b.Name
		} else {
			return a.ID < b.ID
		}
	default: // created_at
		if !a.CreatedAt.Equal(b.CreatedAt) {
			less = a.CreatedAt.Before(b.CreatedAt)
		} else {
			return a.ID < b.ID
		}
	}
	if desc {
		return !less
	}
	return less
}

func (f *fakeStore) ListPrimaryImagesByProductIDs(_ context.Context, productIDs []int64) (map[int64]MediaRecord, error) {
	out := map[int64]MediaRecord{}
	want := make(map[int64]struct{}, len(productIDs))
	for _, id := range productIDs {
		want[id] = struct{}{}
	}
	for _, p := range f.products {
		if _, ok := want[p.ID]; !ok || len(p.Images) == 0 {
			continue
		}
		out[p.ID] = p.Images[0].Media
	}
	return out, nil
}

func (f *fakeStore) GetProductByIDOrSlug(_ context.Context, idOrSlug string) (*ProductRecord, error) {
	for _, p := range f.products {
		if !p.IsActive {
			continue
		}
		if id, err := strconv.ParseInt(idOrSlug, 10, 64); err == nil {
			if p.ID == id {
				cp := p
				return &cp, nil
			}
			continue
		}
		if p.Slug == idOrSlug {
			cp := p
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

// --- attribute/facet metadata ----------------------------------------------

func (f *fakeStore) ListFieldDefinitionsByCategory(_ context.Context, categoryID int64) ([]FieldDefinitionRecord, error) {
	return f.fieldDefsByCategory[categoryID], nil
}

func (f *fakeStore) ListDictionaryValuesByIDs(_ context.Context, ids []int64) ([]DictionaryValueRecord, error) {
	out := []DictionaryValueRecord{}
	for _, id := range ids {
		if d, ok := f.dictValuesByID[id]; ok {
			out = append(out, d)
		}
	}
	return out, nil
}

// --- shared test helpers -----------------------------------------------------

func paginate[T any](items []T, page, limit int) []T {
	if page < 1 {
		page = 1
	}
	start := (page - 1) * limit
	if start >= len(items) {
		return []T{}
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	return items[start:end]
}

func parsePrice(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

func containsFold(haystack, needle string) bool {
	return len(needle) == 0 || indexFold(haystack, needle) >= 0
}

// indexFold is a tiny ASCII-only case-insensitive substring search, enough
// for this package's test fixtures (avoids pulling in strings.ToLower
// allocation semantics that could subtly diverge from Postgres's ILIKE for
// non-ASCII input — not a concern for the fixed English test data used
// here).
func indexFold(haystack, needle string) int {
	hl, nl := len(haystack), len(needle)
	if nl == 0 {
		return 0
	}
	for i := 0; i+nl <= hl; i++ {
		if foldEqual(haystack[i:i+nl], needle) {
			return i
		}
	}
	return -1
}

func foldEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
