// Package content is the Content Module (docs/architecture.md, Level 3 —
// Components of Backend API): read-only storefront browsing of published
// blog/news posts (the `content` tag in docs/api/openapi.yaml). Writing
// posts is a separate, not-yet-started admin task — this package has no
// write path. The Content Module also conceptually owns the field-registry/
// dictionary flexibility described in docs/architecture.md, but that surface
// has no read endpoints of its own yet (catalog reads dictionaries/
// field_definitions directly for attribute/facet resolution) — this package,
// for now, is posts only.
package content

import (
	"time"

	"github.com/prog-time/tg-shop/backend/internal/catalog"
)

// PostRecord mirrors a posts row (migration 00005), plus its resolved cover
// image. CoverImage is nil when cover_media_id is NULL.
//
// CoverImage reuses catalog.MediaRecord (and, in dto.go, catalog.MediaToWire)
// rather than a package-local type: catalog/media.go's MediaRecord/
// MediaToWire/PublicMediaURL are explicitly the shared, PROVISIONAL
// media-resolution primitive both packages need until issue #7's real
// internal/media module supersedes them — see that file's doc comment.
// Importing catalog here does not create a cycle: catalog never imports
// content.
type PostRecord struct {
	ID          int64
	Title       string
	Slug        string
	Body        string
	CoverImage  *catalog.MediaRecord
	PublishedAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// PostFilter parametrizes ListPosts. Page/Limit are caller-normalized (see
// internal/httpx.NormalizePage/NormalizeLimit). SortDesc is effectively
// always true in practice — listPosts' contract only documents
// `published_at` as an allowed sort field (docs/api/openapi.yaml), and the
// storefront always wants newest-first, but the field is kept symmetric with
// catalog's filters rather than hardcoded, in case a future contract change
// allows ascending order explicitly.
type PostFilter struct {
	Page  int
	Limit int

	SortDesc bool
}
