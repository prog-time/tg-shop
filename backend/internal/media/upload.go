package media

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// Per-purpose upload limits, the presigned URL's lifetime, and the shared
// content-type allowlist are issue #7's own two open questions ("TTL корзины
// и лимиты изображений were left open"). Fixed here with the same
// judgment-call discipline already used for internal/auth's 30-day
// RefreshTokenTTL and internal/catalog's DefaultCacheTTL: pick a reasonable
// default, name the constant, and document why — never leave it as an open
// `❓`.
const (
	// MaxProductImageSizeBytes bounds a single product photo. 5 MiB
	// comfortably fits a phone-camera JPEG/WEBP at product-page resolution;
	// anything larger is almost always an unresized original that should be
	// downsized client-side before upload rather than stored as-is.
	MaxProductImageSizeBytes int64 = 5 * 1024 * 1024

	// MaxPostCoverSizeBytes is larger than the product-image limit: blog
	// cover images are wide hero banners, which run bigger than a square
	// product photo at comparable visual quality.
	MaxPostCoverSizeBytes int64 = 8 * 1024 * 1024

	// PresignedUploadTTL is how long a presigned PUT URL remains valid.
	// Long enough to cover a slow mobile upload of an 8 MiB file on a poor
	// connection; short enough that a leaked URL (pasted into a chat,
	// captured by a logging proxy) isn't usable indefinitely.
	PresignedUploadTTL = 15 * time.Minute

	// pendingUploadTTL is how long this package remembers, in Redis, that it
	// issued a given object_key — the mechanism ConfirmMedia uses to reject
	// an object_key the client invented rather than received from a prior
	// CreatePresignedUpload call (see service.go). Deliberately longer than
	// PresignedUploadTTL, not equal to it: the presigned URL itself stays
	// valid for the full 15 minutes, so the tracking record must outlive it
	// plus slack for the client's follow-up POST /media call after the PUT
	// completes. Expiring it at the same instant as the presigned URL would
	// spuriously 404 a legitimate last-second confirm.
	pendingUploadTTL = 30 * time.Minute
)

// allowedContentTypes is the shared allowlist for both MediaPurpose values —
// issue #7's other open question. These three cover every image format a
// browser can decode/encode natively for a product photo or post cover
// without a plugin; anything else (HEIC, TIFF, raw camera formats) is
// rejected and must be converted client-side before upload.
var allowedContentTypes = []string{"image/jpeg", "image/png", "image/webp"}

// contentTypeExtension maps an allowed content type to the file extension
// used when generating an object key — see NewObjectKey's doc comment for
// why this is derived from the validated content_type rather than trusted
// from the client's filename.
var contentTypeExtension = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
}

// maxSizeForPurpose returns the size ceiling for purpose, and false if
// purpose isn't a recognized MediaPurpose value.
func maxSizeForPurpose(purpose openapi.MediaPurpose) (int64, bool) {
	switch purpose {
	case openapi.MediaPurposeProductImage:
		return MaxProductImageSizeBytes, true
	case openapi.MediaPurposePostCover:
		return MaxPostCoverSizeBytes, true
	default:
		return 0, false
	}
}

// isAllowedContentType reports whether ct is in allowedContentTypes.
func isAllowedContentType(ct string) bool {
	for _, allowed := range allowedContentTypes {
		if allowed == ct {
			return true
		}
	}
	return false
}

// NewObjectKey generates a random, collision-free storage key for a new
// upload: "{purpose}/{uuid}{ext}". The client-supplied `filename` is never
// used as, or to derive, the key: trusting it would let a malicious filename
// attempt path traversal (e.g. `../../etc/passwd`) or collide with another
// uploader's key. A random UUID sidesteps both concerns entirely. The
// purpose-prefixed "folder" is purely for humans browsing the bucket (`mc
// ls`, admin tooling) — no code path parses it back out.
func NewObjectKey(purpose openapi.MediaPurpose, contentType string) string {
	return fmt.Sprintf("%s/%s%s", purpose, uuid.NewString(), contentTypeExtension[contentType])
}
