package catalog

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/migrations"
)

// TestRepo_Integration exercises every Repo method's actual SQL against a
// real PostgreSQL instance. Gated behind TEST_DATABASE_URL, same rationale
// and verification procedure as internal/auth/repo_integration_test.go: spin
// up a throwaway postgres:17-alpine container on a free port, point
// TEST_DATABASE_URL at it, `go test`, then tear it down.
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

	t.Run("Categories_ListGetRoundTrip", func(t *testing.T) {
		rootID := mustInsertCategory(t, ctx, pool, nil, "Integration Root", "integration-root", 1, true)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM categories WHERE id = $1`, rootID) })
		childID := mustInsertCategory(t, ctx, pool, &rootID, "Integration Child", "integration-child", 1, true)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM categories WHERE id = $1`, childID) })
		inactiveID := mustInsertCategory(t, ctx, pool, nil, "Integration Inactive", "integration-inactive", 2, false)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM categories WHERE id = $1`, inactiveID) })

		roots, total, err := repo.ListCategories(ctx, CategoryFilter{RootOnly: true, Page: 1, Limit: 100, SortField: "position"})
		if err != nil {
			t.Fatalf("ListCategories: %v", err)
		}
		var found bool
		for _, c := range roots {
			if c.ID == inactiveID {
				t.Fatalf("inactive category must never be listed")
			}
			if c.ID == rootID {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected root category to be listed among %d/%d results", len(roots), total)
		}

		children, _, err := repo.ListCategories(ctx, CategoryFilter{ParentID: &rootID, Page: 1, Limit: 100, SortField: "position"})
		if err != nil {
			t.Fatalf("ListCategories (children): %v", err)
		}
		if len(children) != 1 || children[0].ID != childID {
			t.Fatalf("expected exactly the one child category, got %+v", children)
		}

		byID, err := repo.GetCategoryByIDOrSlug(ctx, "integration-root")
		if err != nil {
			t.Fatalf("GetCategoryByIDOrSlug (slug): %v", err)
		}
		if byID.ID != rootID {
			t.Fatalf("unexpected category by slug: %+v", byID)
		}

		if _, err := repo.GetCategoryByIDOrSlug(ctx, "no-such-slug"); err != ErrNotFound {
			t.Fatalf("GetCategoryByIDOrSlug for missing slug: err = %v, want ErrNotFound", err)
		}
		if _, err := repo.GetCategoryByIDOrSlug(ctx, "integration-inactive"); err != ErrNotFound {
			t.Fatalf("GetCategoryByIDOrSlug for an inactive category must report ErrNotFound, got %v", err)
		}
	})

	t.Run("ProductsAndFacets_FullLifecycle", func(t *testing.T) {
		categoryID := mustInsertCategory(t, ctx, pool, nil, "Integration Facets Category", "integration-facets-category", 1, true)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM categories WHERE id = $1`, categoryID) })

		dictID := mustInsertDictionary(t, ctx, pool, "Integration Size", "integration_size")
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM dictionaries WHERE id = $1`, dictID) })

		activeValueID := mustInsertDictionaryValue(t, ctx, pool, dictID, "M", 1, false)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM dictionary_values WHERE id = $1`, activeValueID) })
		archivedValueID := mustInsertDictionaryValue(t, ctx, pool, dictID, "XL", 2, true)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM dictionary_values WHERE id = $1`, archivedValueID) })

		fieldID := mustInsertFieldDefinition(t, ctx, pool, categoryID, &dictID, "size", "Size", "dictionary")
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM field_definitions WHERE id = $1`, fieldID) })

		mediaID := mustInsertMedia(t, ctx, pool, "integration-bucket", "integration/cover.jpg")
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM media WHERE id = $1`, mediaID) })

		cheapID := mustInsertProduct(t, ctx, pool, categoryID, "Cheap Active", "integration-cheap-active", "10.00", 5,
			`{"`+itoa(fieldID)+`": [`+itoa(activeValueID)+`]}`, true)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM products WHERE id = $1`, cheapID) })
		expensiveID := mustInsertProduct(t, ctx, pool, categoryID, "Expensive Active", "integration-expensive-active", "90.00", 0,
			`{"`+itoa(fieldID)+`": [`+itoa(archivedValueID)+`]}`, true)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM products WHERE id = $1`, expensiveID) })
		inactiveID := mustInsertProduct(t, ctx, pool, categoryID, "Inactive", "integration-inactive-product", "1.00", 1, `{}`, false)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM products WHERE id = $1`, inactiveID) })

		mustExec(t, ctx, pool, `INSERT INTO product_images (product_id, media_id, position, alt) VALUES ($1, $2, 0, 'cover')`, cheapID, mediaID)
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM product_images WHERE product_id = $1`, cheapID) })

		mustExec(t, ctx, pool, `INSERT INTO product_facets (product_id, field_definition_id, dictionary_value_id) VALUES ($1, $2, $3)`, cheapID, fieldID, activeValueID)
		mustExec(t, ctx, pool, `INSERT INTO product_facets (product_id, field_definition_id, dictionary_value_id) VALUES ($1, $2, $3)`, expensiveID, fieldID, archivedValueID)
		t.Cleanup(func() {
			mustExec(t, ctx, pool, `DELETE FROM product_facets WHERE product_id IN ($1, $2)`, cheapID, expensiveID)
		})

		// ListProducts: is_active filter, price range, sort, pagination.
		list, total, err := repo.ListProducts(ctx, ProductFilter{
			CategoryID: &categoryID, Page: 1, Limit: 100, SortField: "price", SortDesc: false,
		})
		if err != nil {
			t.Fatalf("ListProducts: %v", err)
		}
		if total != 2 {
			t.Fatalf("expected 2 active products in category, got %d: %+v", total, list)
		}
		if list[0].ID != cheapID || list[1].ID != expensiveID {
			t.Fatalf("expected price-ascending order (cheap, expensive), got %+v", list)
		}

		filtered, _, err := repo.ListProducts(ctx, ProductFilter{
			CategoryID: &categoryID, PriceGTE: ptr("50.00"), Page: 1, Limit: 100, SortField: "price",
		})
		if err != nil {
			t.Fatalf("ListProducts (price_gte): %v", err)
		}
		if len(filtered) != 1 || filtered[0].ID != expensiveID {
			t.Fatalf("expected only the expensive product, got %+v", filtered)
		}

		// Facet filter: field=activeValue should only match cheapID.
		facetFiltered, _, err := repo.ListProducts(ctx, ProductFilter{
			CategoryID: &categoryID, Page: 1, Limit: 100, SortField: "price",
			Facets: map[int64][]int64{fieldID: {activeValueID}},
		})
		if err != nil {
			t.Fatalf("ListProducts (facet filter): %v", err)
		}
		if len(facetFiltered) != 1 || facetFiltered[0].ID != cheapID {
			t.Fatalf("expected facet filter to isolate the cheap product, got %+v", facetFiltered)
		}

		// GetProductByIDOrSlug: attributes + images attached, inactive hidden.
		product, err := repo.GetProductByIDOrSlug(ctx, "integration-cheap-active")
		if err != nil {
			t.Fatalf("GetProductByIDOrSlug: %v", err)
		}
		if len(product.Images) != 1 || product.Images[0].Media.ID != mediaID {
			t.Fatalf("expected the cover image to be attached, got %+v", product.Images)
		}
		if _, ok := product.Attributes[itoa(fieldID)]; !ok {
			t.Fatalf("expected attributes to include field %d, got %+v", fieldID, product.Attributes)
		}
		if _, err := repo.GetProductByIDOrSlug(ctx, "integration-inactive-product"); err != ErrNotFound {
			t.Fatalf("GetProductByIDOrSlug for an inactive product: err = %v, want ErrNotFound", err)
		}

		// ListPrimaryImagesByProductIDs: batch resolution, no N+1.
		images, err := repo.ListPrimaryImagesByProductIDs(ctx, []int64{cheapID, expensiveID})
		if err != nil {
			t.Fatalf("ListPrimaryImagesByProductIDs: %v", err)
		}
		if _, ok := images[cheapID]; !ok {
			t.Fatalf("expected a primary image for cheapID, got %+v", images)
		}
		if _, ok := images[expensiveID]; ok {
			t.Fatalf("expensiveID has no images and must not appear in the map")
		}

		// GetCategoryPriceRange: MIN/MAX across active products only.
		priceRange, err := repo.GetCategoryPriceRange(ctx, categoryID)
		if err != nil {
			t.Fatalf("GetCategoryPriceRange: %v", err)
		}
		if priceRange.Min != "10.00" || priceRange.Max != "90.00" {
			t.Fatalf("unexpected price range: %+v", priceRange)
		}

		// GetCategoryFacets: archived dictionary values excluded from the
		// "available filters" aggregation, even though the product carrying
		// one still exists and is active.
		facets, err := repo.GetCategoryFacets(ctx, categoryID)
		if err != nil {
			t.Fatalf("GetCategoryFacets: %v", err)
		}
		if len(facets) != 1 {
			t.Fatalf("expected exactly one facet field (archived value's facet excluded), got %+v", facets)
		}
		if len(facets[0].Values) != 1 || facets[0].Values[0].DictionaryValueID != activeValueID {
			t.Fatalf("expected only the active dictionary value in facets, got %+v", facets[0].Values)
		}

		// ListFieldDefinitionsByCategory: includes the field even though it
		// isn't deprecated (sanity: the "include deprecated too" contract is
		// exercised by the fact this doesn't filter is_deprecated at all).
		fieldDefs, err := repo.ListFieldDefinitionsByCategory(ctx, categoryID)
		if err != nil {
			t.Fatalf("ListFieldDefinitionsByCategory: %v", err)
		}
		if len(fieldDefs) != 1 || fieldDefs[0].ID != fieldID {
			t.Fatalf("unexpected field definitions: %+v", fieldDefs)
		}

		// ListDictionaryValuesByIDs: archived value still resolves (for
		// GetProduct's own use on an existing product page).
		dictValues, err := repo.ListDictionaryValuesByIDs(ctx, []int64{activeValueID, archivedValueID})
		if err != nil {
			t.Fatalf("ListDictionaryValuesByIDs: %v", err)
		}
		byID := map[int64]DictionaryValueRecord{}
		for _, d := range dictValues {
			byID[d.ID] = d
		}
		if byID[activeValueID].IsArchived {
			t.Fatalf("expected the active value to report IsArchived=false")
		}
		if !byID[archivedValueID].IsArchived {
			t.Fatalf("expected the archived value to still resolve with IsArchived=true")
		}
	})
}

func mustInsertCategory(t *testing.T, ctx context.Context, pool *pgxpool.Pool, parentID *int64, name, slug string, position int, isActive bool) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO categories (parent_id, name, slug, position, is_active)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id
	`, parentID, name, slug, position, isActive).Scan(&id)
	if err != nil {
		t.Fatalf("insert category: %v", err)
	}
	return id
}

func mustInsertDictionary(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name, code string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO dictionaries (name, code) VALUES ($1, $2) RETURNING id`, name, code).Scan(&id); err != nil {
		t.Fatalf("insert dictionary: %v", err)
	}
	return id
}

func mustInsertDictionaryValue(t *testing.T, ctx context.Context, pool *pgxpool.Pool, dictID int64, value string, position int, archived bool) int64 {
	t.Helper()
	var id int64
	var archivedAt *time.Time
	if archived {
		now := time.Now()
		archivedAt = &now
	}
	err := pool.QueryRow(ctx, `
		INSERT INTO dictionary_values (dictionary_id, value, position, archived_at)
		VALUES ($1, $2, $3, $4)
		RETURNING id
	`, dictID, value, position, archivedAt).Scan(&id)
	if err != nil {
		t.Fatalf("insert dictionary value: %v", err)
	}
	return id
}

func mustInsertFieldDefinition(t *testing.T, ctx context.Context, pool *pgxpool.Pool, categoryID int64, dictionaryID *int64, code, label, typ string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO field_definitions (category_id, dictionary_id, code, label, type)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id
	`, categoryID, dictionaryID, code, label, typ).Scan(&id)
	if err != nil {
		t.Fatalf("insert field definition: %v", err)
	}
	return id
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

func mustInsertProduct(t *testing.T, ctx context.Context, pool *pgxpool.Pool, categoryID int64, name, slug, price string, stock int, attributesJSON string, isActive bool) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO products (category_id, name, slug, price, stock, attributes, is_active)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)
		RETURNING id
	`, categoryID, name, slug, price, stock, attributesJSON, isActive).Scan(&id)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	return id
}

func mustExec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("cleanup exec %q: %v", sql, err)
	}
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }
