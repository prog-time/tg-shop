package catalog

import (
	"strings"
	"time"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// MediaRecord mirrors a `media` row (migration 00004): a stored object's
// metadata.
//
// SUPERSEDED (not yet migrated): issue #7 built the real Media Module —
// internal/media.Record is now the canonical shape, and internal/media.
// ToWire/internal/media.PublicURL are the canonical conversions this type's
// MediaToWire/PublicMediaURL below duplicate. This copy is intentionally
// left in place rather than replaced in the same change that introduced
// internal/media, since catalog's read paths (and their existing tests) are
// already exercised against this exact type and touching them wasn't
// warranted just to deduplicate a few lines. If either shape changes, keep
// the other in sync — see internal/media/media.go's own cross-reference
// back to here.
type MediaRecord struct {
	ID          int64
	Bucket      string
	ObjectKey   string
	ContentType string
	SizeBytes   int64
	Width       *int
	Height      *int
	CreatedAt   time.Time
}

// PublicMediaURL builds the storefront-facing URL for a stored object.
//
// SUPERSEDED by internal/media.PublicURL (see MediaRecord's doc comment
// above) — kept here unchanged rather than migrated in the same change.
// Path-style (`{base}/{bucket}/{key}`), matching
// S3_USE_PATH_STYLE=true (the project default — see .env.example and
// docker-compose.yml) and docs/architecture.md's storage rules: `storage`
// is the one data service exposed externally, read-only, and objects are
// served anonymously (`mc anonymous set download`, docker-compose.yml) — no
// signature is needed for a public GET, unlike the presigned admin-upload
// URLs docs/architecture.md describes for the write path (out of scope
// here). baseURL is config.Config.S3PublicURL (`$MEDIA_HOST`, e.g.
// `http://media.example.com`).
func PublicMediaURL(baseURL, bucket, objectKey string) string {
	return strings.TrimRight(baseURL, "/") + "/" + bucket + "/" + objectKey
}

// MediaToWire converts a MediaRecord into the generated openapi.Media wire
// type, resolving Url via PublicMediaURL. Centralized here (rather than
// duplicated per call site) since every image reference in this package's
// responses — Category.image, ProductImage.media, ProductListItem
// .primary_image, and content.Post.cover_image — goes through it.
func MediaToWire(m MediaRecord, baseURL string) openapi.Media {
	return openapi.Media{
		Id:          m.ID,
		Bucket:      m.Bucket,
		ObjectKey:   m.ObjectKey,
		Url:         PublicMediaURL(baseURL, m.Bucket, m.ObjectKey),
		ContentType: m.ContentType,
		SizeBytes:   m.SizeBytes,
		Width:       m.Width,
		Height:      m.Height,
		CreatedAt:   m.CreatedAt,
	}
}
