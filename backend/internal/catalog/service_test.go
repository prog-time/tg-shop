package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

func ptr[T any](v T) *T { return &v }

func seedCategory(store *fakeStore, id int64, parentID *int64, name, slug string, position int) CategoryRecord {
	c := CategoryRecord{
		ID: id, ParentID: parentID, Name: name, Slug: slug, Position: position,
		IsActive: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	store.categories = append(store.categories, c)
	return c
}

func seedProduct(store *fakeStore, id, categoryID int64, name, slug, price string, stock int, attrs map[string]any, createdAt time.Time) ProductRecord {
	rawAttrs := map[string]json.RawMessage{}
	for k, v := range attrs {
		b, _ := json.Marshal(v)
		rawAttrs[k] = b
	}
	p := ProductRecord{
		ID: id, CategoryID: categoryID, Name: name, Slug: slug, Price: price, Stock: stock,
		IsActive: true, Attributes: rawAttrs, CreatedAt: createdAt, UpdatedAt: createdAt,
	}
	store.products = append(store.products, p)
	return p
}

func newTestService(store *fakeStore) *Service {
	return &Service{Repo: store, PublicMediaBaseURL: "https://media.example.com"}
}

// --- ListCategories ----------------------------------------------------------

func TestService_ListCategories_DefaultsToRootOnlyFalseAndPositionSort(t *testing.T) {
	store := newFakeStore()
	seedCategory(store, 1, nil, "Shoes", "shoes", 2)
	seedCategory(store, 2, nil, "Bags", "bags", 1)
	svc := newTestService(store)

	result, err := svc.ListCategories(context.Background(), openapi.ListCategoriesParams{})
	if err != nil {
		t.Fatalf("ListCategories: %v", err)
	}
	if len(result.Items) != 2 {
		t.Fatalf("expected 2 categories, got %d", len(result.Items))
	}
	if result.Items[0].Slug != "bags" || result.Items[1].Slug != "shoes" {
		t.Fatalf("expected position-ascending order (bags, shoes), got (%s, %s)", result.Items[0].Slug, result.Items[1].Slug)
	}
	if result.Meta.Total != 2 || result.Meta.Page != 1 || result.Meta.Limit != 20 {
		t.Fatalf("unexpected pagination meta: %+v", result.Meta)
	}
}

func TestService_ListCategories_ParentIdNullFiltersToRootOnly(t *testing.T) {
	store := newFakeStore()
	seedCategory(store, 1, nil, "Root", "root", 1)
	seedCategory(store, 2, ptr(int64(1)), "Child", "child", 1)
	svc := newTestService(store)

	result, err := svc.ListCategories(context.Background(), openapi.ListCategoriesParams{ParentId: ptr("null")})
	if err != nil {
		t.Fatalf("ListCategories: %v", err)
	}
	if len(result.Items) != 1 || result.Items[0].Slug != "root" {
		t.Fatalf("expected only the root category, got %+v", result.Items)
	}
}

// --- GetCategory -------------------------------------------------------------

func TestService_GetCategory_Found(t *testing.T) {
	store := newFakeStore()
	seedCategory(store, 1, nil, "Shoes", "shoes", 1)
	svc := newTestService(store)

	c, err := svc.GetCategory(context.Background(), "shoes")
	if err != nil {
		t.Fatalf("GetCategory: %v", err)
	}
	if c.Id != 1 || c.Name != "Shoes" {
		t.Fatalf("unexpected category: %+v", c)
	}
}

func TestService_GetCategory_NotFoundReturnsErrNotFound(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)

	_, err := svc.GetCategory(context.Background(), "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

// --- GetCategoryFacets ---------------------------------------------------

func TestService_GetCategoryFacets_ComposesFacetsAndPriceRange(t *testing.T) {
	store := newFakeStore()
	seedCategory(store, 1, nil, "Shoes", "shoes", 1)
	store.facetsByCategory[1] = []FacetRecord{
		{FieldDefinitionID: 10, Code: "size", Label: "Size", Type: "dictionary", Values: []FacetValueRecord{
			{DictionaryValueID: 100, Value: "M", Count: 3},
		}},
	}
	store.priceRangeByCategory[1] = PriceRange{Min: "10.00", Max: "50.00"}
	svc := newTestService(store)

	result, err := svc.GetCategoryFacets(context.Background(), "shoes")
	if err != nil {
		t.Fatalf("GetCategoryFacets: %v", err)
	}
	if len(result.Facets) != 1 || result.Facets[0].Code != "size" {
		t.Fatalf("unexpected facets: %+v", result.Facets)
	}
	if result.PriceMin != "10.00" || result.PriceMax != "50.00" {
		t.Fatalf("unexpected price range: min=%s max=%s", result.PriceMin, result.PriceMax)
	}
}

func TestService_GetCategoryFacets_UnknownCategoryReturnsErrNotFound(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)

	_, err := svc.GetCategoryFacets(context.Background(), "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

// --- ListProducts --------------------------------------------------------

func TestService_ListProducts_FiltersByCategoryPriceAndInStock(t *testing.T) {
	store := newFakeStore()
	now := time.Now()
	seedProduct(store, 1, 10, "Cheap In Stock", "cheap", "5.00", 3, nil, now)
	seedProduct(store, 2, 10, "Mid Out Of Stock", "mid", "15.00", 0, nil, now.Add(time.Second))
	seedProduct(store, 3, 10, "Expensive In Stock", "expensive", "50.00", 1, nil, now.Add(2*time.Second))
	seedProduct(store, 4, 20, "Other Category", "other", "15.00", 5, nil, now.Add(3*time.Second))
	svc := newTestService(store)

	result, err := svc.ListProducts(context.Background(), openapi.ListProductsParams{
		CategoryId: ptr(int64(10)),
		PriceGte:   ptr("10.00"),
		PriceLte:   ptr("60.00"),
		InStock:    ptr(true),
	})
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if len(result.Items) != 1 || result.Items[0].Slug != "expensive" {
		t.Fatalf("expected only 'expensive' to match, got %+v", result.Items)
	}
}

func TestService_ListProducts_FacetFilterANDsAcrossFieldsORsWithinField(t *testing.T) {
	store := newFakeStore()
	now := time.Now()
	// size=101 (S), color=201 (red)
	seedProduct(store, 1, 1, "Red Small", "red-small", "10.00", 1,
		map[string]any{"10": []int64{101}, "11": []int64{201}}, now)
	// size=102 (M), color=201 (red)
	seedProduct(store, 2, 1, "Red Medium", "red-medium", "10.00", 1,
		map[string]any{"10": []int64{102}, "11": []int64{201}}, now)
	// size=101 (S), color=202 (blue)
	seedProduct(store, 3, 1, "Blue Small", "blue-small", "10.00", 1,
		map[string]any{"10": []int64{101}, "11": []int64{202}}, now)
	svc := newTestService(store)

	// (size=S OR size=M) AND (color=red) -> red-small, red-medium
	result, err := svc.ListProducts(context.Background(), openapi.ListProductsParams{
		Facet: ptr([]string{"10:101", "10:102", "11:201"}),
	})
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if len(result.Items) != 2 {
		t.Fatalf("expected 2 products, got %d: %+v", len(result.Items), result.Items)
	}
	for _, item := range result.Items {
		if item.Slug != "red-small" && item.Slug != "red-medium" {
			t.Fatalf("unexpected product in facet-filtered result: %s", item.Slug)
		}
	}
}

func TestService_ListProducts_DefaultSortIsCreatedAtDescending(t *testing.T) {
	store := newFakeStore()
	now := time.Now()
	seedProduct(store, 1, 1, "Oldest", "oldest", "10.00", 1, nil, now)
	seedProduct(store, 2, 1, "Newest", "newest", "10.00", 1, nil, now.Add(time.Hour))
	svc := newTestService(store)

	result, err := svc.ListProducts(context.Background(), openapi.ListProductsParams{})
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if len(result.Items) != 2 || result.Items[0].Slug != "newest" || result.Items[1].Slug != "oldest" {
		t.Fatalf("expected newest-first order, got %+v", result.Items)
	}
}

func TestService_ListProducts_PaginationMeta(t *testing.T) {
	store := newFakeStore()
	now := time.Now()
	for i := int64(1); i <= 25; i++ {
		seedProduct(store, i, 1, "Product", "product-"+string(rune('a'+i)), "10.00", 1, nil, now.Add(time.Duration(i)*time.Second))
	}
	svc := newTestService(store)

	result, err := svc.ListProducts(context.Background(), openapi.ListProductsParams{Page: ptr(2), Limit: ptr(10)})
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if len(result.Items) != 10 {
		t.Fatalf("expected page of 10 items, got %d", len(result.Items))
	}
	if result.Meta.Total != 25 || result.Meta.TotalPages != 3 || result.Meta.Page != 2 {
		t.Fatalf("unexpected pagination meta: %+v", result.Meta)
	}
}

func TestService_ListProducts_InvalidPriceGteReturnsValidationError(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)

	_, err := svc.ListProducts(context.Background(), openapi.ListProductsParams{PriceGte: ptr("not-a-price")})
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "price_gte" {
		t.Fatalf("err = %v, want *ValidationError{Field: price_gte}", err)
	}
}

func TestService_ListProducts_InvalidFacetTokenReturnsValidationError(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)

	_, err := svc.ListProducts(context.Background(), openapi.ListProductsParams{Facet: ptr([]string{"not-valid"})})
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "facet" {
		t.Fatalf("err = %v, want *ValidationError{Field: facet}", err)
	}
}

func TestService_ListProducts_UnrecognizedSortReturnsValidationError(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)

	_, err := svc.ListProducts(context.Background(), openapi.ListProductsParams{Sort: ptr("bogus_field")})
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "sort" {
		t.Fatalf("err = %v, want *ValidationError{Field: sort}", err)
	}
}

func TestService_ListProducts_PrimaryImageResolvedFromFirstImage(t *testing.T) {
	store := newFakeStore()
	now := time.Now()
	p := seedProduct(store, 1, 1, "With Image", "with-image", "10.00", 1, nil, now)
	store.products[len(store.products)-1].Images = []ProductImageRecord{
		{Media: MediaRecord{ID: 5, Bucket: "b", ObjectKey: "k.jpg"}, Position: 0},
	}
	_ = p
	svc := newTestService(store)

	result, err := svc.ListProducts(context.Background(), openapi.ListProductsParams{})
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if len(result.Items) != 1 || result.Items[0].PrimaryImage == nil {
		t.Fatalf("expected primary image to be resolved, got %+v", result.Items)
	}
	if result.Items[0].PrimaryImage.Url != "https://media.example.com/b/k.jpg" {
		t.Fatalf("unexpected primary image URL: %s", result.Items[0].PrimaryImage.Url)
	}
}

// --- GetProduct ------------------------------------------------------------

func TestService_GetProduct_ResolvesDictionaryAttributesToText(t *testing.T) {
	store := newFakeStore()
	seedProduct(store, 1, 1, "Shoe", "shoe", "10.00", 1, map[string]any{"10": []int64{101}}, time.Now())
	store.fieldDefsByCategory[1] = []FieldDefinitionRecord{
		{ID: 10, CategoryID: 1, Code: "size", Label: "Size", Type: "dictionary"},
	}
	store.dictValuesByID[101] = DictionaryValueRecord{ID: 101, Value: "M", IsArchived: false}
	svc := newTestService(store)

	p, err := svc.GetProduct(context.Background(), "shoe")
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if len(p.Attributes) != 1 {
		t.Fatalf("expected 1 resolved attribute, got %+v", p.Attributes)
	}
	av := p.Attributes[0]
	if av.Code != "size" || av.DictionaryValues == nil || len(*av.DictionaryValues) != 1 {
		t.Fatalf("unexpected attribute value: %+v", av)
	}
	if (*av.DictionaryValues)[0].Value != "M" {
		t.Fatalf("unexpected resolved dictionary value: %+v", (*av.DictionaryValues)[0])
	}
}

func TestService_GetProduct_ArchivedDictionaryValueStillResolvesWithFlag(t *testing.T) {
	store := newFakeStore()
	seedProduct(store, 1, 1, "Shoe", "shoe", "10.00", 1, map[string]any{"10": []int64{101}}, time.Now())
	store.fieldDefsByCategory[1] = []FieldDefinitionRecord{
		{ID: 10, CategoryID: 1, Code: "size", Label: "Size", Type: "dictionary"},
	}
	store.dictValuesByID[101] = DictionaryValueRecord{ID: 101, Value: "M", IsArchived: true}
	svc := newTestService(store)

	p, err := svc.GetProduct(context.Background(), "shoe")
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	refs := *p.Attributes[0].DictionaryValues
	if len(refs) != 1 || !refs[0].IsArchived {
		t.Fatalf("expected the archived value to still resolve with is_archived=true, got %+v", refs)
	}
}

func TestService_GetProduct_NotFoundReturnsErrNotFound(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)

	_, err := svc.GetProduct(context.Background(), "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

// --- caching (miniredis) ----------------------------------------------------

func newTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	return redis.NewClient(&redis.Options{Addr: mr.Addr()})
}

// countingStore wraps fakeStore to count ListCategories calls, so the cache
// test can assert the repository is hit exactly once across two identical
// requests.
type countingStore struct {
	*fakeStore
	listCategoriesCalls int
}

func (c *countingStore) ListCategories(ctx context.Context, f CategoryFilter) ([]CategoryRecord, int, error) {
	c.listCategoriesCalls++
	return c.fakeStore.ListCategories(ctx, f)
}

func TestService_ListCategories_SecondIdenticalCallHitsCache(t *testing.T) {
	inner := newFakeStore()
	seedCategory(inner, 1, nil, "Shoes", "shoes", 1)
	store := &countingStore{fakeStore: inner}

	svc := &Service{Repo: store, Cache: newTestRedis(t), CacheTTL: time.Minute}

	if _, err := svc.ListCategories(context.Background(), openapi.ListCategoriesParams{}); err != nil {
		t.Fatalf("ListCategories (1st): %v", err)
	}
	if _, err := svc.ListCategories(context.Background(), openapi.ListCategoriesParams{}); err != nil {
		t.Fatalf("ListCategories (2nd): %v", err)
	}
	if store.listCategoriesCalls != 1 {
		t.Fatalf("expected the repo to be hit exactly once (2nd call served from cache), got %d calls", store.listCategoriesCalls)
	}
}

func TestService_ListCategories_CacheOutageDegradesToRepo(t *testing.T) {
	inner := newFakeStore()
	seedCategory(inner, 1, nil, "Shoes", "shoes", 1)
	store := &countingStore{fakeStore: inner}

	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	svc := &Service{Repo: store, Cache: client, CacheTTL: time.Minute}

	if _, err := svc.ListCategories(context.Background(), openapi.ListCategoriesParams{}); err != nil {
		t.Fatalf("ListCategories (1st): %v", err)
	}

	// Simulate a Redis outage: close the connection so every subsequent
	// Get/Set fails. Service must still serve the request from Repo rather
	// than erroring — Redis is cache-only (docs/architecture.md), never a
	// source of truth, and its unavailability must never break a read.
	mr.Close()

	if _, err := svc.ListCategories(context.Background(), openapi.ListCategoriesParams{}); err != nil {
		t.Fatalf("ListCategories (post-outage): %v", err)
	}
	if store.listCategoriesCalls != 2 {
		t.Fatalf("expected the repo to be hit again once the cache is unavailable, got %d calls", store.listCategoriesCalls)
	}
}
