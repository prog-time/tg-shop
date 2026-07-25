// Package media is the Media Module (docs/architecture.md, Level 3 —
// Components of Backend API): presigned uploads to MinIO/S3, confirming an
// uploaded object as a `media` row, and resolving stored objects to their
// public read URL (the `media` tag in docs/api/openapi.yaml). Per
// docs/architecture.md ("к файловому хранилищу — только Media Module"), this
// is the only package that talks to S3 directly; file bytes never pass
// through `api` at all — only presigned URLs and metadata do.
package media

import (
	"strings"
	"time"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// Record mirrors a `media` row (migration 00004).
//
// This is the canonical shape for a stored object, now that issue #7 (this
// package) has built the real Media Module. internal/catalog/media.go
// predates this package and still carries its own provisional
// MediaRecord/PublicMediaURL — that copy is intentionally left in place
// rather than migrated in this same change (touching catalog's already-
// tested read paths isn't warranted just to deduplicate a few lines), but
// its doc comment now cross-references this package as the canonical
// implementation. Keep the two in sync if either's shape changes.
type Record struct {
	ID          int64
	Bucket      string
	ObjectKey   string
	ContentType string
	SizeBytes   int64
	Width       *int
	Height      *int
	CreatedAt   time.Time
}

// PublicURL builds the public-facing URL for a stored object: path-style
// `{base}/{bucket}/{key}`, matching S3_USE_PATH_STYLE=true (the project
// default — see .env.example/docker-compose.yml) and docs/architecture.md's
// storage rules: `storage` is the one data service exposed externally,
// read-only, objects served anonymously (`mc anonymous set download`) — no
// signature is needed for a public GET, unlike the presigned upload URLs
// this package issues for the write path (see upload.go). baseURL is
// config.Config.S3PublicURL (`$MEDIA_HOST`, e.g. `http://media.example.com`).
func PublicURL(baseURL, bucket, objectKey string) string {
	return strings.TrimRight(baseURL, "/") + "/" + bucket + "/" + objectKey
}

// ToWire converts a Record into the generated openapi.Media wire type,
// resolving Url via PublicURL.
func ToWire(m Record, baseURL string) openapi.Media {
	return openapi.Media{
		Id:          m.ID,
		Bucket:      m.Bucket,
		ObjectKey:   m.ObjectKey,
		Url:         PublicURL(baseURL, m.Bucket, m.ObjectKey),
		ContentType: m.ContentType,
		SizeBytes:   m.SizeBytes,
		Width:       m.Width,
		Height:      m.Height,
		CreatedAt:   m.CreatedAt,
	}
}
