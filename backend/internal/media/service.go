package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/redis/go-redis/v9"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// ValidationError signals a caller-supplied PresignUploadRequest field
// failed contract validation (unknown purpose, disallowed content_type, or
// size_bytes over the purpose's limit — createPresignedUpload's documented
// 422). Handlers translate this into the unified 422 VALIDATION_ERROR
// envelope.
type ValidationError struct {
	Field string
	Issue string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Issue) }

// ConfirmMedia's three documented non-2xx outcomes. docs/api/openapi.yaml's
// description text distinguishes "object_key was never issued" from "the
// object isn't present in the bucket yet", but both map to the same 404
// NOT_FOUND response — Service keeps them as distinct sentinels anyway so a
// caller (or a future contract revision) that wants to tell them apart can.
var (
	ErrNotIssued        = errors.New("media: object_key was not issued by a prior presigned upload")
	ErrObjectMissing    = errors.New("media: object not present in bucket yet")
	ErrAlreadyConfirmed = errors.New("media: object_key already confirmed as media")

	// ErrUploadViolatesDeclaredLimits is ConfirmMedia's fourth outcome
	// (docs/api/openapi.yaml's documented 422 on confirmMedia): the object
	// that actually landed in the bucket exceeds the purpose's size limit,
	// or its stored content-type doesn't match what was declared (and
	// therefore allowlist-checked) at presign time. CreatePresignedUpload
	// only validates the client's *claim* about content_type/size_bytes —
	// minio-go's PresignedPutObject embeds no server-side policy MinIO
	// enforces on the PUT itself, so this is the only point where the
	// actual bytes are checked against the limit. A single sentinel covers
	// both checks: from the client's perspective both mean the same thing,
	// "what you uploaded doesn't match what you declared," and both are
	// fixed the same way (re-presign and re-upload correctly).
	ErrUploadViolatesDeclaredLimits = errors.New("media: uploaded object violates the size/content-type declared at presign time")
)

// Presigner is the one *minio.Client method Service.CreatePresignedUpload
// needs. Narrowed to an interface (rather than depending on *minio.Client
// directly) so unit tests can substitute a fake instead of a live MinIO —
// see fake_s3_test.go.
type Presigner interface {
	PresignedPutObject(ctx context.Context, bucketName, objectName string, expires time.Duration) (*url.URL, error)
}

// StatObjecter is the one *minio.Client method Service.ConfirmMedia needs,
// for the same reason as Presigner.
type StatObjecter interface {
	StatObject(ctx context.Context, bucketName, objectName string, opts minio.StatObjectOptions) (minio.ObjectInfo, error)
}

// pendingUpload is the Redis-stored record of one issued-but-unconfirmed
// object_key — see Pending's doc comment on Service.
type pendingUpload struct {
	Purpose openapi.MediaPurpose `json:"purpose"`
	// ContentType and SizeBytes are the client's *declared* values, already
	// validated against the purpose's allowlist/limit by
	// CreatePresignedUpload (see there). ConfirmMedia re-checks the actual
	// object in the bucket against these — not against the request body's
	// own claims a second time — because they're the server's own record of
	// what was authorized, and a client cannot rewrite Redis.
	ContentType     string    `json:"content_type"`
	SizeBytes       int64     `json:"size_bytes"`
	IssuedByAdminID int64     `json:"issued_by_admin_id"`
	IssuedAt        time.Time `json:"issued_at"`
}

func pendingKey(objectKey string) string { return "media:pending:" + objectKey }

// Service implements the Media Module's business logic: request validation,
// object-key generation, presigning, and confirm-time verification. HTTP
// decoding/encoding lives in handlers.go; Service never touches net/http.
type Service struct {
	Repo Store

	// PublicS3 signs upload URLs against S3_PUBLIC_URL; InternalS3 performs
	// server-side verification against S3_ENDPOINT. See s3.go's S3Config
	// doc comments for the full rationale (docs/architecture.md's
	// presigned-URL rule).
	PublicS3   Presigner
	InternalS3 StatObjecter

	Bucket        string
	PublicBaseURL string

	// Pending tracks issued-but-unconfirmed object keys in Redis, so
	// ConfirmMedia can reject an object_key the client invented rather than
	// received from a prior CreatePresignedUpload call — without this, any
	// staff session could register an arbitrary bucket object (or one it
	// never uploaded) as `media` by guessing/reusing a key. A short-TTL
	// Redis record (see upload.go's pendingUploadTTL) is enough: the window
	// that matters is "between presign and confirm", not "forever" — once
	// consumed by a successful confirm, the record is deleted (see
	// ConfirmMedia below), and an unconsumed one simply expires on its own.
	// Redis is the right store here (not PostgreSQL): this is transient
	// coordination state, not a durable record — the durable one is the
	// `media` row ConfirmMedia creates on success.
	Pending *redis.Client
}

// CreatePresignedUpload implements POST /media/presigned-uploads.
// issuedByAdminID is recorded on the pending record purely for audit
// context (not read back by ConfirmMedia — any staff session, not only the
// one that requested the upload, can complete the confirm step, matching
// the contract's plain "Staff-only" framing rather than a per-session
// restriction).
func (s *Service) CreatePresignedUpload(ctx context.Context, req openapi.PresignUploadRequest, issuedByAdminID int64) (*openapi.PresignedUpload, error) {
	maxSize, ok := maxSizeForPurpose(req.Purpose)
	if !ok {
		return nil, &ValidationError{
			Field: "purpose",
			Issue: fmt.Sprintf("must be one of: %s, %s", openapi.MediaPurposeProductImage, openapi.MediaPurposePostCover),
		}
	}
	if !isAllowedContentType(req.ContentType) {
		return nil, &ValidationError{
			Field: "content_type",
			Issue: fmt.Sprintf("must be one of: %s", strings.Join(allowedContentTypes, ", ")),
		}
	}
	if req.SizeBytes <= 0 || req.SizeBytes > maxSize {
		return nil, &ValidationError{
			Field: "size_bytes",
			Issue: fmt.Sprintf("must be between 1 and %d bytes for purpose %q", maxSize, req.Purpose),
		}
	}

	objectKey := NewObjectKey(req.Purpose, req.ContentType)

	uploadURL, err := s.PublicS3.PresignedPutObject(ctx, s.Bucket, objectKey, PresignedUploadTTL)
	if err != nil {
		return nil, fmt.Errorf("presign upload: %w", err)
	}

	pending := pendingUpload{
		Purpose:         req.Purpose,
		ContentType:     req.ContentType,
		SizeBytes:       req.SizeBytes,
		IssuedByAdminID: issuedByAdminID,
		IssuedAt:        time.Now().UTC(),
	}
	raw, err := json.Marshal(pending)
	if err != nil {
		return nil, fmt.Errorf("marshal pending upload: %w", err)
	}
	if err := s.Pending.Set(ctx, pendingKey(objectKey), raw, pendingUploadTTL).Err(); err != nil {
		return nil, fmt.Errorf("record pending upload: %w", err)
	}

	requiredHeaders := map[string]string{"Content-Type": req.ContentType}
	return &openapi.PresignedUpload{
		UploadUrl:           uploadURL.String(),
		UploadMethod:        "PUT",
		ObjectKey:           objectKey,
		RequiredHeaders:     &requiredHeaders,
		ExpiresAt:           time.Now().Add(PresignedUploadTTL),
		MaxSizeBytes:        maxSize,
		AllowedContentTypes: append([]string(nil), allowedContentTypes...),
	}, nil
}

// ConfirmMedia implements POST /media.
func (s *Service) ConfirmMedia(ctx context.Context, req openapi.ConfirmMediaRequest) (*openapi.Media, error) {
	raw, err := s.Pending.Get(ctx, pendingKey(req.ObjectKey)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotIssued
	}
	if err != nil {
		return nil, fmt.Errorf("load pending upload: %w", err)
	}
	var pending pendingUpload
	if err := json.Unmarshal(raw, &pending); err != nil {
		return nil, fmt.Errorf("decode pending upload: %w", err)
	}

	// Verify the object actually landed in the bucket — never trust the
	// client's claim that the PUT succeeded.
	info, err := s.InternalS3.StatObject(ctx, s.Bucket, req.ObjectKey, minio.StatObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, ErrObjectMissing
		}
		return nil, fmt.Errorf("stat object: %w", err)
	}

	// CreatePresignedUpload only validates the *declared* content_type and
	// size_bytes before issuing the URL (SEC-001) — minio-go's
	// PresignedPutObject embeds no server-side policy MinIO enforces on the
	// PUT itself, so nothing before this point stops the actual uploaded
	// bytes from being larger than allowed, or a different content-type
	// than declared. This is the one place both are checked against the
	// real object.
	//
	// Size is checked against maxSizeForPurpose (the authoritative
	// per-purpose limit, the same one CreatePresignedUpload enforced) —
	// not exact equality against pending.SizeBytes — because minor
	// encoding/transfer differences between the declared and actual byte
	// count are fine; only exceeding the limit matters.
	//
	// Content-type is checked for exact equality against pending.ContentType
	// (the declared value, already allowlist-checked at presign time), not
	// re-checked against the bare allowlist again — a bare allowlist
	// re-check would let a client declare image/jpeg, get allowlisted, then
	// upload a same-allowlisted-but-different image/webp file. Exact
	// equality against the declared value closes that swap.
	if maxSize, ok := maxSizeForPurpose(pending.Purpose); !ok || info.Size > maxSize {
		// Conservative: delete the pending record rather than let it expire
		// on its own TTL. A violating upload must not get a second confirm
		// attempt against the same object_key — the client has to re-presign
		// (and thus re-declare, re-validate, and re-upload) from scratch.
		_ = s.Pending.Del(ctx, pendingKey(req.ObjectKey)).Err()
		return nil, ErrUploadViolatesDeclaredLimits
	}
	if info.ContentType != pending.ContentType {
		_ = s.Pending.Del(ctx, pendingKey(req.ObjectKey)).Err()
		return nil, ErrUploadViolatesDeclaredLimits
	}

	exists, err := s.Repo.ObjectKeyExists(ctx, req.ObjectKey)
	if err != nil {
		return nil, fmt.Errorf("check object_key existence: %w", err)
	}
	if exists {
		return nil, ErrAlreadyConfirmed
	}

	// The mismatch check above already guarantees info.ContentType equals
	// pending.ContentType (a mismatch, including an empty string from a
	// server that doesn't echo ContentType on StatObject, would have
	// returned ErrUploadViolatesDeclaredLimits before reaching here) — so
	// info.ContentType is used directly, with no fallback needed.
	record, err := s.Repo.InsertMedia(ctx, InsertMediaParams{
		Bucket:      s.Bucket,
		ObjectKey:   req.ObjectKey,
		ContentType: info.ContentType,
		SizeBytes:   info.Size,
		Width:       req.Width,
		Height:      req.Height,
	})
	if err != nil {
		if errors.Is(err, ErrAlreadyExists) {
			return nil, ErrAlreadyConfirmed
		}
		return nil, fmt.Errorf("insert media: %w", err)
	}

	// Best-effort: on failure the record simply lives out its own TTL
	// (upload.go's pendingUploadTTL) rather than blocking the response —
	// the object_key is now durably registered in PostgreSQL either way, so
	// a leftover pending record can no longer cause a duplicate confirm
	// (ObjectKeyExists above would already reject it).
	_ = s.Pending.Del(ctx, pendingKey(req.ObjectKey)).Err()

	wire := ToWire(*record, s.PublicBaseURL)
	return &wire, nil
}

// GetMedia implements GET /media/{mediaId}.
func (s *Service) GetMedia(ctx context.Context, id int64) (*openapi.Media, error) {
	record, err := s.Repo.GetMediaByID(ctx, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get media: %w", err)
	}
	wire := ToWire(*record, s.PublicBaseURL)
	return &wire, nil
}
