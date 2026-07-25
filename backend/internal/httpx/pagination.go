package httpx

// Pagination defaults and limits, matching the contract's Page/Limit
// parameters (docs/api/openapi.yaml components/parameters/Page, Limit).
// Centralized here so every list endpoint across every domain package
// defaults and clamps identically instead of redefining these numbers.
const (
	DefaultPage  = 1
	DefaultLimit = 20
	MaxLimit     = 100
	MinLimit     = 1
)

// NormalizePage returns p if it is a valid (>=1) page number, or DefaultPage
// when p is nil or out of range. The contract's `page` parameter is
// `minimum: 1, default: 1`.
func NormalizePage(p *int) int {
	if p == nil || *p < 1 {
		return DefaultPage
	}
	return *p
}

// NormalizeLimit returns l clamped to [MinLimit, MaxLimit], or DefaultLimit
// when l is nil. The contract's `limit` parameter is
// `minimum: 1, maximum: 100, default: 20`.
func NormalizeLimit(l *int) int {
	if l == nil {
		return DefaultLimit
	}
	if *l < MinLimit {
		return MinLimit
	}
	if *l > MaxLimit {
		return MaxLimit
	}
	return *l
}

// TotalPages computes PaginationMeta.total_pages from a row count and the
// effective page size. Returns 0 for a non-positive limit rather than
// dividing by zero (defensive; NormalizeLimit already guarantees limit >= 1
// on every real call path).
func TotalPages(total, limit int) int {
	if limit <= 0 {
		return 0
	}
	return (total + limit - 1) / limit
}

// Offset computes the SQL OFFSET for a 1-indexed page and page size.
func Offset(page, limit int) int {
	if page < 1 {
		page = 1
	}
	return (page - 1) * limit
}
