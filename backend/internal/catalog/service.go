package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// DefaultCacheTTL bounds how stale a cached catalog response can be. This
// task (issue #6) is read-only — there is no admin write path yet, so there
// is nothing to invalidate on write. 60s is a judgment call: short enough
// that a manager's future catalog edit (admin catalog CRUD — a separate,
// not-yet-started task) is never visibly wrong for more than a minute once
// that path exists, long enough to absorb realistic storefront traffic
// bursts on the hot listProducts/getCategoryFacets endpoints (the ones
// issue #6 explicitly calls out) without hammering Postgres on every page
// view.
//
// IMPORTANT: once the admin catalog-write task lands, it MUST add active
// invalidation (DEL the affected keys, or a pattern SCAN+DEL over
// "cache:catalog:*" for a blunt-but-correct option) on every category/
// product/facet-affecting write, rather than relying on this TTL alone —
// see docs/architecture.md's Redis rule ("кэш каталога... с инвалидацией
// при записи").
const DefaultCacheTTL = 60 * time.Second

var (
	moneyPattern = regexp.MustCompile(`^\d+(\.\d{1,2})?$`)
	facetPattern = regexp.MustCompile(`^\d+:\d+$`)
)

// ValidationError signals a caller-supplied query parameter failed contract
// validation (malformed price_gte/price_lte, malformed facet token, or an
// unrecognized sort field on an operation whose contract documents a 400
// response — currently only listProducts; see parseSingleSort's callers).
// Handlers translate this into the unified 400 VALIDATION_ERROR envelope.
type ValidationError struct {
	Field string
	Issue string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Issue) }

// Service implements the Catalog Module's business logic: parameter
// normalization/validation, cache-aside reads, and assembling the generated
// openapi.* wire types from Store records. HTTP decoding/encoding lives in
// handlers.go; Service never touches net/http.
type Service struct {
	Repo Store

	// Cache is optional: a nil Cache disables caching entirely (every read
	// falls through to Repo) rather than erroring, so tests and any future
	// Redis-outage degrade gracefully — Redis is cache-only per
	// docs/architecture.md, never a source of truth.
	Cache *redis.Client

	// PublicMediaBaseURL is config.Config.S3PublicURL, used to resolve
	// stored objects into read URLs — see media.go.
	PublicMediaBaseURL string

	// CacheTTL overrides DefaultCacheTTL when set (tests use a short TTL or
	// leave Cache nil entirely).
	CacheTTL time.Duration
}

func (s *Service) ttl() time.Duration {
	if s.CacheTTL > 0 {
		return s.CacheTTL
	}
	return DefaultCacheTTL
}

func (s *Service) cacheGet(ctx context.Context, key string, dst any) bool {
	if s.Cache == nil {
		return false
	}
	raw, err := s.Cache.Get(ctx, key).Bytes()
	if err != nil {
		return false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false
	}
	return true
}

// cacheSet is best-effort: a write failure never fails the request. Redis is
// a cache, not a source of truth (docs/architecture.md) — an outage must
// degrade to "always compute from Postgres", not break reads.
func (s *Service) cacheSet(ctx context.Context, key string, v any) {
	if s.Cache == nil {
		return
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = s.Cache.Set(ctx, key, raw, s.ttl()).Err()
}

func cacheKey(parts ...string) string {
	return "cache:catalog:" + strings.Join(parts, ":")
}

func hashSignature(sig string) string {
	sum := sha256.Sum256([]byte(sig))
	return hex.EncodeToString(sum[:])
}

// parseSingleSort extracts the first token in a comma-separated `sort`
// value (each token optionally `-`-prefixed for descending) that matches an
// allowed field name. The contract's sort parameters are nominally
// multi-field ("Comma-separated fields"), but every query this package
// builds sorts by exactly one indexed column plus `id` as a tiebreaker (see
// repo.go and the issue #6 db-agent handoff) — a second sort token, if any,
// is ignored. Returns field="" when nothing recognized matched.
func parseSingleSort(raw string, allowed map[string]bool) (field string, desc bool) {
	for _, tok := range strings.Split(raw, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		d := false
		if strings.HasPrefix(tok, "-") {
			d = true
			tok = tok[1:]
		}
		if allowed[tok] {
			return tok, d
		}
	}
	return "", false
}

func parseFacetParams(raw []string) (map[int64][]int64, error) {
	out := map[int64][]int64{}
	for _, item := range raw {
		if !facetPattern.MatchString(item) {
			return nil, &ValidationError{Field: "facet", Issue: `each value must match "^\d+:\d+$"`}
		}
		parts := strings.SplitN(item, ":", 2)
		fieldID, _ := strconv.ParseInt(parts[0], 10, 64) // already validated by facetPattern
		valueID, _ := strconv.ParseInt(parts[1], 10, 64)
		out[fieldID] = append(out[fieldID], valueID)
	}
	return out, nil
}

func categoryFilterSignature(f CategoryFilter) string {
	parent := "-"
	if f.ParentID != nil {
		parent = strconv.FormatInt(*f.ParentID, 10)
	}
	return fmt.Sprintf("root=%t|parent=%s|page=%d|limit=%d|sort=%s|desc=%t",
		f.RootOnly, parent, f.Page, f.Limit, f.SortField, f.SortDesc)
}

func productFilterSignature(f ProductFilter) string {
	cat, q, gte, lte, stock := "-", "-", "-", "-", "-"
	if f.CategoryID != nil {
		cat = strconv.FormatInt(*f.CategoryID, 10)
	}
	if f.Q != nil {
		q = *f.Q
	}
	if f.PriceGTE != nil {
		gte = *f.PriceGTE
	}
	if f.PriceLTE != nil {
		lte = *f.PriceLTE
	}
	if f.InStock != nil {
		stock = strconv.FormatBool(*f.InStock)
	}

	fieldIDs := make([]int64, 0, len(f.Facets))
	for id := range f.Facets {
		fieldIDs = append(fieldIDs, id)
	}
	sort.Slice(fieldIDs, func(i, j int) bool { return fieldIDs[i] < fieldIDs[j] })
	facetParts := make([]string, 0, len(fieldIDs))
	for _, id := range fieldIDs {
		vals := append([]int64(nil), f.Facets[id]...)
		sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
		strVals := make([]string, len(vals))
		for i, v := range vals {
			strVals[i] = strconv.FormatInt(v, 10)
		}
		facetParts = append(facetParts, fmt.Sprintf("%d:%s", id, strings.Join(strVals, ",")))
	}

	return fmt.Sprintf("cat=%s|q=%s|gte=%s|lte=%s|stock=%s|facets=%s|page=%d|limit=%d|sort=%s|desc=%t",
		cat, q, gte, lte, stock, strings.Join(facetParts, ";"), f.Page, f.Limit, f.SortField, f.SortDesc)
}

// --- categories ------------------------------------------------------------

// CategoryListResult is ListCategories' return shape: the wire items plus
// pagination meta, cached together so a cache hit needs no further work.
type CategoryListResult struct {
	Items []openapi.Category
	Meta  openapi.PaginationMeta
}

// ListCategories implements GET /categories.
func (s *Service) ListCategories(ctx context.Context, params openapi.ListCategoriesParams) (*CategoryListResult, error) {
	f := CategoryFilter{
		Page:      httpx.NormalizePage(params.Page),
		Limit:     httpx.NormalizeLimit(params.Limit),
		SortField: "position",
	}
	if params.ParentId != nil {
		switch raw := *params.ParentId; {
		case raw == "null":
			f.RootOnly = true
		default:
			if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
				f.ParentID = &id
			}
			// Malformed parent_id (neither "null" nor an integer) is
			// leniently ignored — listCategories documents only 401/500,
			// no 400 (docs/api/openapi.yaml), so this package doesn't
			// invent one; see CategoryFilter's doc comment.
		}
	}
	if params.Sort != nil {
		if field, desc := parseSingleSort(*params.Sort, map[string]bool{"position": true, "name": true}); field != "" {
			f.SortField = field
			f.SortDesc = desc
		}
	}

	key := cacheKey("categories", hashSignature(categoryFilterSignature(f)))
	var cached CategoryListResult
	if s.cacheGet(ctx, key, &cached) {
		return &cached, nil
	}

	records, total, err := s.Repo.ListCategories(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("list categories: %w", err)
	}

	items := make([]openapi.Category, 0, len(records))
	for _, c := range records {
		items = append(items, categoryToWire(c))
	}

	result := &CategoryListResult{
		Items: items,
		Meta: openapi.PaginationMeta{
			Page: f.Page, Limit: f.Limit, Total: total, TotalPages: httpx.TotalPages(total, f.Limit),
		},
	}
	s.cacheSet(ctx, key, result)
	return result, nil
}

// GetCategory implements GET /categories/{categoryId}.
func (s *Service) GetCategory(ctx context.Context, idOrSlug string) (*openapi.Category, error) {
	key := cacheKey("category", idOrSlug)
	var cached openapi.Category
	if s.cacheGet(ctx, key, &cached) {
		return &cached, nil
	}

	c, err := s.Repo.GetCategoryByIDOrSlug(ctx, idOrSlug)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get category: %w", err)
	}

	wire := categoryToWire(*c)
	s.cacheSet(ctx, key, wire)
	return &wire, nil
}

// CategoryFacetsResult is GetCategoryFacets' return shape.
type CategoryFacetsResult struct {
	Facets   []openapi.Facet
	PriceMin openapi.Money
	PriceMax openapi.Money
}

// GetCategoryFacets implements GET /categories/{categoryId}/facets.
func (s *Service) GetCategoryFacets(ctx context.Context, idOrSlug string) (*CategoryFacetsResult, error) {
	category, err := s.Repo.GetCategoryByIDOrSlug(ctx, idOrSlug)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("resolve category: %w", err)
	}

	key := cacheKey("facets", strconv.FormatInt(category.ID, 10))
	var cached CategoryFacetsResult
	if s.cacheGet(ctx, key, &cached) {
		return &cached, nil
	}

	facetRecords, err := s.Repo.GetCategoryFacets(ctx, category.ID)
	if err != nil {
		return nil, fmt.Errorf("get category facets: %w", err)
	}
	priceRange, err := s.Repo.GetCategoryPriceRange(ctx, category.ID)
	if err != nil {
		return nil, fmt.Errorf("get category price range: %w", err)
	}

	wireFacets := make([]openapi.Facet, 0, len(facetRecords))
	for _, f := range facetRecords {
		wireFacets = append(wireFacets, facetToWire(f))
	}

	result := &CategoryFacetsResult{Facets: wireFacets, PriceMin: priceRange.Min, PriceMax: priceRange.Max}
	s.cacheSet(ctx, key, result)
	return result, nil
}

// --- products ----------------------------------------------------------

// ProductListResult is ListProducts' return shape.
type ProductListResult struct {
	Items []openapi.ProductListItem
	Meta  openapi.PaginationMeta
}

// ListProducts implements GET /products. Returns *ValidationError for a
// malformed price_gte/price_lte/facet or an unrecognized sort field —
// listProducts is the one operation in this package whose contract
// documents a 400 response (docs/api/openapi.yaml).
func (s *Service) ListProducts(ctx context.Context, params openapi.ListProductsParams) (*ProductListResult, error) {
	f := ProductFilter{
		CategoryID: params.CategoryId,
		Q:          params.Q,
		InStock:    params.InStock,
		Page:       httpx.NormalizePage(params.Page),
		Limit:      httpx.NormalizeLimit(params.Limit),
		SortField:  "created_at",
		SortDesc:   true,
	}

	if params.PriceGte != nil {
		if !moneyPattern.MatchString(*params.PriceGte) {
			return nil, &ValidationError{Field: "price_gte", Issue: `must match "^\d+(\.\d{1,2})?$"`}
		}
		f.PriceGTE = params.PriceGte
	}
	if params.PriceLte != nil {
		if !moneyPattern.MatchString(*params.PriceLte) {
			return nil, &ValidationError{Field: "price_lte", Issue: `must match "^\d+(\.\d{1,2})?$"`}
		}
		f.PriceLTE = params.PriceLte
	}
	if params.Facet != nil {
		facets, err := parseFacetParams(*params.Facet)
		if err != nil {
			return nil, err
		}
		f.Facets = facets
	}
	if params.Sort != nil {
		allowed := map[string]bool{"price": true, "name": true, "created_at": true}
		field, desc := parseSingleSort(*params.Sort, allowed)
		if field == "" {
			return nil, &ValidationError{Field: "sort", Issue: "allowed values: price, name, created_at (optionally `-`-prefixed)"}
		}
		f.SortField = field
		f.SortDesc = desc
	}

	key := cacheKey("products", hashSignature(productFilterSignature(f)))
	var cached ProductListResult
	if s.cacheGet(ctx, key, &cached) {
		return &cached, nil
	}

	records, total, err := s.Repo.ListProducts(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("list products: %w", err)
	}

	ids := make([]int64, len(records))
	for i, rec := range records {
		ids[i] = rec.ID
	}
	images, err := s.Repo.ListPrimaryImagesByProductIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list primary images: %w", err)
	}

	items := make([]openapi.ProductListItem, 0, len(records))
	for _, rec := range records {
		if img, ok := images[rec.ID]; ok {
			rec.PrimaryImage = &img
		}
		items = append(items, productListItemToWire(rec, s.PublicMediaBaseURL))
	}

	result := &ProductListResult{
		Items: items,
		Meta: openapi.PaginationMeta{
			Page: f.Page, Limit: f.Limit, Total: total, TotalPages: httpx.TotalPages(total, f.Limit),
		},
	}
	s.cacheSet(ctx, key, result)
	return result, nil
}

// GetProduct implements GET /products/{productId}.
func (s *Service) GetProduct(ctx context.Context, idOrSlug string) (*openapi.Product, error) {
	key := cacheKey("product", idOrSlug)
	var cached openapi.Product
	if s.cacheGet(ctx, key, &cached) {
		return &cached, nil
	}

	p, err := s.Repo.GetProductByIDOrSlug(ctx, idOrSlug)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get product: %w", err)
	}

	fieldDefs, err := s.Repo.ListFieldDefinitionsByCategory(ctx, p.CategoryID)
	if err != nil {
		return nil, fmt.Errorf("list field definitions: %w", err)
	}

	dictIDs := collectDictionaryValueIDs(p.Attributes, fieldDefs)
	dictValues, err := s.Repo.ListDictionaryValuesByIDs(ctx, dictIDs)
	if err != nil {
		return nil, fmt.Errorf("list dictionary values: %w", err)
	}
	dictByID := make(map[int64]DictionaryValueRecord, len(dictValues))
	for _, d := range dictValues {
		dictByID[d.ID] = d
	}

	wire, err := productToWire(*p, fieldDefs, dictByID, s.PublicMediaBaseURL)
	if err != nil {
		return nil, fmt.Errorf("build product response: %w", err)
	}

	s.cacheSet(ctx, key, wire)
	return &wire, nil
}

// collectDictionaryValueIDs gathers every dictionary_value_id referenced by
// a dictionary/dictionary_multi attribute the product actually carries, so
// Service.GetProduct can batch-resolve them in one query.
func collectDictionaryValueIDs(attrs map[string]json.RawMessage, fieldDefs []FieldDefinitionRecord) []int64 {
	var ids []int64
	for _, fd := range fieldDefs {
		if fd.Type != string(openapi.FieldDefinitionTypeDictionary) && fd.Type != string(openapi.FieldDefinitionTypeDictionaryMulti) {
			continue
		}
		raw, ok := attrs[strconv.FormatInt(fd.ID, 10)]
		if !ok {
			continue
		}
		var fieldIDs []int64
		if err := json.Unmarshal(raw, &fieldIDs); err != nil {
			// Malformed entry — surfaced properly (and fails the request)
			// again in dto.go's attributeValueToWire; here we just don't
			// let it block resolving every other attribute.
			continue
		}
		ids = append(ids, fieldIDs...)
	}
	return ids
}
