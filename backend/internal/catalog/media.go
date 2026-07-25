package catalog

import (
	"strings"
	"time"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// MediaRecord mirrors a `media` row (migration 00004): a stored object's
// metadata. There is no `internal/media` package yet — the real Media
// Module (docs/architecture.md, issue #7 "Корзина и модуль media":
// presigned uploads, confirm, admin CRUD) hasn't been built. catalog and
// content (which also has cover images on posts) both need to resolve
// stored objects into a public read URL for their read-only responses, so
// this lives here as the shared primitive until issue #7 supersedes it.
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
// PROVISIONAL: this is a placeholder for the real Media Module's URL logic
// (issue #7). Product/category/post images must resolve to *some* URL for
// this task's read endpoints to be usable, and there is nothing else to
// delegate to yet. Path-style (`{base}/{bucket}/{key}`), matching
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
