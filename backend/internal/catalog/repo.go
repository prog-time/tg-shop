package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned by repository lookups that find no matching row
// (or a row that exists but is filtered out by is_active/published_at —
// the storefront never distinguishes "doesn't exist" from "not visible").
var ErrNotFound = errors.New("catalog: not found")

// Store is the persistence contract Service depends on. *Repo (below) is the
// production implementation backed by pgx; tests substitute an in-memory
// fake so business-logic coverage (filtering, sorting, pagination math,
// attribute/facet resolution) doesn't require a live database. The SQL in
// *Repo's methods is exercised for real separately (see
// repo_integration_test.go), following internal/auth's pattern.
type Store interface {
	ListCategories(ctx context.Context, f CategoryFilter) ([]CategoryRecord, int, error)
	GetCategoryByIDOrSlug(ctx context.Context, idOrSlug string) (*CategoryRecord, error)
	GetCategoryPriceRange(ctx context.Context, categoryID int64) (PriceRange, error)
	GetCategoryFacets(ctx context.Context, categoryID int64) ([]FacetRecord, error)

	ListProducts(ctx context.Context, f ProductFilter) ([]ProductListRecord, int, error)
	GetProductByIDOrSlug(ctx context.Context, idOrSlug string) (*ProductRecord, error)
	ListPrimaryImagesByProductIDs(ctx context.Context, productIDs []int64) (map[int64]MediaRecord, error)

	ListFieldDefinitionsByCategory(ctx context.Context, categoryID int64) ([]FieldDefinitionRecord, error)
	ListDictionaryValuesByIDs(ctx context.Context, ids []int64) ([]DictionaryValueRecord, error)
}

// Repo is the pgx-backed persistence for the Catalog Module. Per ADR-005/the
// project's no-ORM rule, it is hand-written SQL over pgxpool — no query
// builder, no generated repository. catalog is conceptually the only writer
// of products/categories/product_facets (docs/architecture.md); this
// package has no write methods at all, so that invariant can't be broken
// from here regardless.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo builds a Repo over an already-connected pool (api owns the pool's
// lifecycle; see cmd/api/main.go).
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

var _ Store = (*Repo)(nil)

// --- categories --------------------------------------------------------

// ListCategories returns active categories matching f, plus the total count
// (ignoring Page/Limit) for pagination meta.
func (r *Repo) ListCategories(ctx context.Context, f CategoryFilter) ([]CategoryRecord, int, error) {
	var conds []string
	var args []any
	conds = append(conds, "is_active = true")

	switch {
	case f.RootOnly:
		conds = append(conds, "parent_id IS NULL")
	case f.ParentID != nil:
		args = append(args, *f.ParentID)
		conds = append(conds, fmt.Sprintf("parent_id = $%d", len(args)))
	}
	whereSQL := strings.Join(conds, " AND ")

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM categories WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count categories: %w", err)
	}

	orderCol := "position"
	if f.SortField == "name" {
		orderCol = "name"
	}
	dir := "ASC"
	if f.SortDesc {
		dir = "DESC"
	}

	selectArgs := append(append([]any{}, args...), f.Limit, offset(f.Page, f.Limit))
	query := fmt.Sprintf(`
		SELECT id, parent_id, name, slug, position, is_active, created_at, updated_at
		FROM categories
		WHERE %s
		ORDER BY %s %s, id
		LIMIT $%d OFFSET $%d
	`, whereSQL, orderCol, dir, len(selectArgs)-1, len(selectArgs))

	rows, err := r.pool.Query(ctx, query, selectArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list categories: %w", err)
	}
	defer rows.Close()

	items := []CategoryRecord{}
	for rows.Next() {
		var c CategoryRecord
		if err := rows.Scan(&c.ID, &c.ParentID, &c.Name, &c.Slug, &c.Position, &c.IsActive, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan category: %w", err)
		}
		items = append(items, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list categories: %w", err)
	}
	return items, total, nil
}

const categorySelectCols = `id, parent_id, name, slug, position, is_active, created_at, updated_at`

func scanCategory(row pgx.Row) (*CategoryRecord, error) {
	var c CategoryRecord
	if err := row.Scan(&c.ID, &c.ParentID, &c.Name, &c.Slug, &c.Position, &c.IsActive, &c.CreatedAt, &c.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan category: %w", err)
	}
	return &c, nil
}

// GetCategoryByIDOrSlug looks up one active category by id (if idOrSlug
// parses as an integer) or slug otherwise — the contract's CategoryIdOrSlug
// path parameter accepts either.
func (r *Repo) GetCategoryByIDOrSlug(ctx context.Context, idOrSlug string) (*CategoryRecord, error) {
	if id, err := strconv.ParseInt(idOrSlug, 10, 64); err == nil {
		row := r.pool.QueryRow(ctx, `SELECT `+categorySelectCols+` FROM categories WHERE id = $1 AND is_active = true`, id)
		return scanCategory(row)
	}
	row := r.pool.QueryRow(ctx, `SELECT `+categorySelectCols+` FROM categories WHERE slug = $1 AND is_active = true`, idOrSlug)
	return scanCategory(row)
}

// GetCategoryPriceRange returns the min/max price across the category's
// active products. When the category has no active products (or doesn't
// exist), MIN/MAX are SQL NULL — this returns "0.00"/"0.00" in that case
// (a judgment call: the contract's price_range.min/max are non-nullable
// Money strings, so *some* value has to stand in for "no products yet").
func (r *Repo) GetCategoryPriceRange(ctx context.Context, categoryID int64) (PriceRange, error) {
	var min, max *string
	err := r.pool.QueryRow(ctx, `
		SELECT MIN(price)::text, MAX(price)::text
		FROM products
		WHERE category_id = $1 AND is_active = true
	`, categoryID).Scan(&min, &max)
	if err != nil {
		return PriceRange{}, fmt.Errorf("get category price range: %w", err)
	}
	pr := PriceRange{Min: "0.00", Max: "0.00"}
	if min != nil {
		pr.Min = *min
	}
	if max != nil {
		pr.Max = *max
	}
	return pr, nil
}

// GetCategoryFacets aggregates product_facets for every active product in
// categoryID into the set of filterable dictionary fields and their values
// with counts. Archived dictionary values are excluded (dv.archived_at IS
// NULL) — this is the "available filters" side of the archiving asymmetry
// documented in docs/api/openapi.yaml's getProduct/getCategoryFacets
// descriptions: an archived value must still resolve on a product that
// already carries it (GetProductByIDOrSlug, no archived filter there), but
// must not be offered as a new filter choice here.
func (r *Repo) GetCategoryFacets(ctx context.Context, categoryID int64) ([]FacetRecord, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT fd.id, fd.code, fd.label, fd.type, dv.id, dv.value, COUNT(*)
		FROM product_facets pf
		JOIN products p ON p.id = pf.product_id
		JOIN field_definitions fd ON fd.id = pf.field_definition_id
		JOIN dictionary_values dv ON dv.id = pf.dictionary_value_id AND dv.archived_at IS NULL
		WHERE p.category_id = $1 AND p.is_active = true
		GROUP BY fd.id, fd.code, fd.label, fd.type, fd.position, dv.id, dv.value, dv.position
		ORDER BY fd.position, fd.id, dv.position, dv.id
	`, categoryID)
	if err != nil {
		return nil, fmt.Errorf("get category facets: %w", err)
	}
	defer rows.Close()

	facetsByField := map[int64]*FacetRecord{}
	var order []int64
	for rows.Next() {
		var fieldID, dvID int64
		var code, label, typ, value string
		var count int
		if err := rows.Scan(&fieldID, &code, &label, &typ, &dvID, &value, &count); err != nil {
			return nil, fmt.Errorf("scan category facet: %w", err)
		}
		f, ok := facetsByField[fieldID]
		if !ok {
			f = &FacetRecord{FieldDefinitionID: fieldID, Code: code, Label: label, Type: typ}
			facetsByField[fieldID] = f
			order = append(order, fieldID)
		}
		f.Values = append(f.Values, FacetValueRecord{DictionaryValueID: dvID, Value: value, Count: count})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get category facets: %w", err)
	}

	result := make([]FacetRecord, 0, len(order))
	for _, id := range order {
		result = append(result, *facetsByField[id])
	}
	return result, nil
}

// --- products ------------------------------------------------------------

// escapeLike escapes LIKE/ILIKE metacharacters in a user-supplied substring
// so a `q` containing `%` or `_` is matched literally rather than as a
// wildcard.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// buildProductWhere renders f into a WHERE clause (without the "WHERE "
// keyword) and its positional args, shared by ListProducts' count and
// select queries so the two can never drift apart. Filtering/sorting here
// only ever touches indexed columns and product_facets — never a JSONB scan
// of attributes — per ADR-002 and the listProducts contract description.
func buildProductWhere(f ProductFilter) (string, []any) {
	conds := []string{"p.is_active = true"}
	var args []any

	if f.CategoryID != nil {
		args = append(args, *f.CategoryID)
		conds = append(conds, fmt.Sprintf("p.category_id = $%d", len(args)))
	}
	if f.Q != nil && strings.TrimSpace(*f.Q) != "" {
		args = append(args, "%"+escapeLike(*f.Q)+"%")
		conds = append(conds, fmt.Sprintf(`p.name ILIKE $%d ESCAPE '\'`, len(args)))
	}
	if f.PriceGTE != nil {
		args = append(args, *f.PriceGTE)
		conds = append(conds, fmt.Sprintf("p.price >= $%d::numeric", len(args)))
	}
	if f.PriceLTE != nil {
		args = append(args, *f.PriceLTE)
		conds = append(conds, fmt.Sprintf("p.price <= $%d::numeric", len(args)))
	}
	if f.InStock != nil && *f.InStock {
		conds = append(conds, "p.stock > 0")
	}

	fieldIDs := make([]int64, 0, len(f.Facets))
	for id := range f.Facets {
		fieldIDs = append(fieldIDs, id)
	}
	sort.Slice(fieldIDs, func(i, j int) bool { return fieldIDs[i] < fieldIDs[j] })
	for _, fieldID := range fieldIDs {
		values := f.Facets[fieldID]
		if len(values) == 0 {
			continue
		}
		args = append(args, fieldID)
		fieldArgIdx := len(args)
		placeholders := make([]string, len(values))
		for i, v := range values {
			args = append(args, v)
			placeholders[i] = fmt.Sprintf("$%d", len(args))
		}
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM product_facets pf WHERE pf.product_id = p.id AND pf.field_definition_id = $%d AND pf.dictionary_value_id IN (%s))",
			fieldArgIdx, strings.Join(placeholders, ", "),
		))
	}

	return strings.Join(conds, " AND "), args
}

// ListProducts returns the reduced product projection matching f (see
// ProductListRecord), plus the total count (ignoring Page/Limit). Primary
// images are NOT attached here — see ListPrimaryImagesByProductIDs; Service
// batches that as a second query over the returned ids rather than doing it
// per-row, to avoid an N+1.
func (r *Repo) ListProducts(ctx context.Context, f ProductFilter) ([]ProductListRecord, int, error) {
	whereSQL, args := buildProductWhere(f)

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM products p WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count products: %w", err)
	}

	orderCol := "p.created_at"
	switch f.SortField {
	case "price":
		orderCol = "p.price"
	case "name":
		orderCol = "p.name"
	}
	dir := "ASC"
	if f.SortDesc {
		dir = "DESC"
	}

	selectArgs := append(append([]any{}, args...), f.Limit, offset(f.Page, f.Limit))
	query := fmt.Sprintf(`
		SELECT p.id, p.category_id, p.name, p.slug, p.price::text, p.stock
		FROM products p
		WHERE %s
		ORDER BY %s %s, p.id
		LIMIT $%d OFFSET $%d
	`, whereSQL, orderCol, dir, len(selectArgs)-1, len(selectArgs))

	rows, err := r.pool.Query(ctx, query, selectArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list products: %w", err)
	}
	defer rows.Close()

	items := []ProductListRecord{}
	for rows.Next() {
		var it ProductListRecord
		if err := rows.Scan(&it.ID, &it.CategoryID, &it.Name, &it.Slug, &it.Price, &it.Stock); err != nil {
			return nil, 0, fmt.Errorf("scan product: %w", err)
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list products: %w", err)
	}
	return items, total, nil
}

// ListPrimaryImagesByProductIDs batch-resolves each product's lowest-
// position image in a single query (DISTINCT ON), so ListProducts callers
// never issue one images query per row.
func (r *Repo) ListPrimaryImagesByProductIDs(ctx context.Context, productIDs []int64) (map[int64]MediaRecord, error) {
	out := map[int64]MediaRecord{}
	if len(productIDs) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT DISTINCT ON (pi.product_id)
			pi.product_id, m.id, m.bucket, m.object_key, m.content_type, m.size, m.width, m.height, m.created_at
		FROM product_images pi
		JOIN media m ON m.id = pi.media_id
		WHERE pi.product_id = ANY($1)
		ORDER BY pi.product_id, pi.position, pi.id
	`, productIDs)
	if err != nil {
		return nil, fmt.Errorf("list primary images: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var productID int64
		var m MediaRecord
		if err := rows.Scan(&productID, &m.ID, &m.Bucket, &m.ObjectKey, &m.ContentType, &m.SizeBytes, &m.Width, &m.Height, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan primary image: %w", err)
		}
		out[productID] = m
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list primary images: %w", err)
	}
	return out, nil
}

// GetProductByIDOrSlug looks up one active product (by id if idOrSlug parses
// as an integer, by slug otherwise) with its images attached, ordered by
// position. Attributes are returned raw (see ProductRecord.Attributes) —
// Service resolves them against field_definitions/dictionary_values.
func (r *Repo) GetProductByIDOrSlug(ctx context.Context, idOrSlug string) (*ProductRecord, error) {
	const cols = `id, category_id, name, slug, price::text, stock, attributes, is_active, created_at, updated_at`
	var row pgx.Row
	if id, err := strconv.ParseInt(idOrSlug, 10, 64); err == nil {
		row = r.pool.QueryRow(ctx, `SELECT `+cols+` FROM products WHERE id = $1 AND is_active = true`, id)
	} else {
		row = r.pool.QueryRow(ctx, `SELECT `+cols+` FROM products WHERE slug = $1 AND is_active = true`, idOrSlug)
	}

	var p ProductRecord
	var rawAttrs []byte
	if err := row.Scan(&p.ID, &p.CategoryID, &p.Name, &p.Slug, &p.Price, &p.Stock, &rawAttrs, &p.IsActive, &p.CreatedAt, &p.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan product: %w", err)
	}
	if len(rawAttrs) > 0 {
		if err := json.Unmarshal(rawAttrs, &p.Attributes); err != nil {
			return nil, fmt.Errorf("decode product attributes: %w", err)
		}
	}

	imgRows, err := r.pool.Query(ctx, `
		SELECT m.id, m.bucket, m.object_key, m.content_type, m.size, m.width, m.height, m.created_at, pi.position, pi.alt
		FROM product_images pi
		JOIN media m ON m.id = pi.media_id
		WHERE pi.product_id = $1
		ORDER BY pi.position, pi.id
	`, p.ID)
	if err != nil {
		return nil, fmt.Errorf("query product images: %w", err)
	}
	defer imgRows.Close()

	for imgRows.Next() {
		var img ProductImageRecord
		var alt string
		if err := imgRows.Scan(&img.Media.ID, &img.Media.Bucket, &img.Media.ObjectKey, &img.Media.ContentType,
			&img.Media.SizeBytes, &img.Media.Width, &img.Media.Height, &img.Media.CreatedAt, &img.Position, &alt); err != nil {
			return nil, fmt.Errorf("scan product image: %w", err)
		}
		if alt != "" {
			img.Alt = &alt
		}
		p.Images = append(p.Images, img)
	}
	if err := imgRows.Err(); err != nil {
		return nil, fmt.Errorf("query product images: %w", err)
	}

	return &p, nil
}

// --- attribute/facet metadata --------------------------------------------

// ListFieldDefinitionsByCategory returns every field definition for
// categoryID, including deprecated ones (is_deprecated = true). Deprecated
// fields are never deleted — a product created before deprecation must
// still resolve its attribute against the field's label/type when its own
// page is requested (docs/architecture.md: "поле не удаляется, а
// помечается устаревшим"), the same discipline as archived dictionary
// values.
func (r *Repo) ListFieldDefinitionsByCategory(ctx context.Context, categoryID int64) ([]FieldDefinitionRecord, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, category_id, dictionary_id, code, label, type, position, is_deprecated
		FROM field_definitions
		WHERE category_id = $1
		ORDER BY position, id
	`, categoryID)
	if err != nil {
		return nil, fmt.Errorf("list field definitions: %w", err)
	}
	defer rows.Close()

	items := []FieldDefinitionRecord{}
	for rows.Next() {
		var fd FieldDefinitionRecord
		if err := rows.Scan(&fd.ID, &fd.CategoryID, &fd.DictionaryID, &fd.Code, &fd.Label, &fd.Type, &fd.Position, &fd.IsDeprecated); err != nil {
			return nil, fmt.Errorf("scan field definition: %w", err)
		}
		items = append(items, fd)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list field definitions: %w", err)
	}
	return items, nil
}

// ListDictionaryValuesByIDs batch-resolves dictionary value ids to their
// current label + archived state. Archived values (archived_at NOT NULL)
// ARE included — GetProduct must still resolve them on a product that
// already references them (ADR-002); it is GetCategoryFacets that excludes
// archived values, by filtering in SQL before this method is ever involved.
func (r *Repo) ListDictionaryValuesByIDs(ctx context.Context, ids []int64) ([]DictionaryValueRecord, error) {
	out := []DictionaryValueRecord{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT id, value, archived_at FROM dictionary_values WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("list dictionary values: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var d DictionaryValueRecord
		var archivedAt *time.Time
		if err := rows.Scan(&d.ID, &d.Value, &archivedAt); err != nil {
			return nil, fmt.Errorf("scan dictionary value: %w", err)
		}
		d.IsArchived = archivedAt != nil
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list dictionary values: %w", err)
	}
	return out, nil
}

func offset(page, limit int) int {
	if page < 1 {
		page = 1
	}
	return (page - 1) * limit
}
