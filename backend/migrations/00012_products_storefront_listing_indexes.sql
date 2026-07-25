-- +goose Up
-- Issue #6 (catalog/content read modules): GET /products supports category_id,
-- price_gte/price_lte and sort=price|name|created_at (openapi.yaml listProducts),
-- and GET /categories/{id}/facets returns a price_range (min/max) alongside the
-- facet counts. None of that is served by the existing indexes: products only
-- has category_id and slug indexed, there is no index on price/name/created_at
-- at all, and nothing excludes inactive products from a sort/range scan. Every
-- one of these queries would degrade to a sequential scan of products (or a
-- full sort in memory) as the catalog grows.
--
-- All six indexes are partial on is_active = true: the storefront never reads
-- inactive products (that's the admin task), so indexing them would only add
-- write cost and bloat, mirroring the existing partial-index style used for
-- dictionary_values and posts.
--
-- Each index carries a trailing `id` column purely as a uniqueness tie-breaker.
-- `price`/`name`/`created_at` are not unique, so "give me the next page after
-- row X" needs (sort_col, id) to identify a single row to resume from. The
-- OpenAPI contract currently exposes offset-style page/limit/total/total_pages
-- (see components.parameters.Page/Limit and components.schemas.PaginationMeta),
-- so the immediate use is `ORDER BY sort_col, id LIMIT/OFFSET`; the same
-- indexes also serve a future keyset predicate `WHERE (sort_col, id) > (?, ?)`
-- unchanged if the API ever moves off OFFSET for deep pagination — the pending
-- "cursor vs offset" question in TASK-20260716-catalog-read-api.md is an API
-- contract decision, not a schema one.
--
-- category_id leads the first three indexes because it is an equality filter
-- (the dominant storefront pattern: browsing one category) and should sort
-- before the range/order columns per standard composite-index ordering. The
-- category_id-less triple below covers whole-catalog listing/sorting when no
-- category is selected. sort=name is covered the same way as price/created_at:
-- catalog.service.go's allowed-sort set and repo.go's ORDER BY mapping treat
-- it as a first-class option, so it gets the same category-scoped and
-- whole-catalog partial index as the other two sort columns.
CREATE INDEX products_active_category_price_idx
    ON products (category_id, price, id) WHERE is_active = true;
CREATE INDEX products_active_category_created_idx
    ON products (category_id, created_at, id) WHERE is_active = true;
CREATE INDEX products_active_category_name_idx
    ON products (category_id, name, id) WHERE is_active = true;
CREATE INDEX products_active_price_idx
    ON products (price, id) WHERE is_active = true;
CREATE INDEX products_active_created_idx
    ON products (created_at, id) WHERE is_active = true;
CREATE INDEX products_active_name_idx
    ON products (name, id) WHERE is_active = true;

-- +goose Down
DROP INDEX products_active_name_idx;
DROP INDEX products_active_created_idx;
DROP INDEX products_active_price_idx;
DROP INDEX products_active_category_name_idx;
DROP INDEX products_active_category_created_idx;
DROP INDEX products_active_category_price_idx;
