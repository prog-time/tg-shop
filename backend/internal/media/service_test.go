package media

import (
	"context"
	"errors"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/minio/minio-go/v7"
	"github.com/redis/go-redis/v9"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

func newTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	return redis.NewClient(&redis.Options{Addr: mr.Addr()})
}

func newTestService(t *testing.T, store *fakeStore, presigner Presigner, stat StatObjecter) *Service {
	t.Helper()
	return &Service{
		Repo:          store,
		PublicS3:      presigner,
		InternalS3:    stat,
		Bucket:        "tgshop-media",
		PublicBaseURL: "https://media.example.com",
		Pending:       newTestRedis(t),
	}
}

func TestService_CreatePresignedUpload_Success(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{url: mustParseURL("https://media.example.com/tgshop-media/product_image/abc.jpg?sig=1")}, nil)

	req := openapi.PresignUploadRequest{
		Filename: "photo.jpg", ContentType: "image/jpeg", SizeBytes: 1024, Purpose: openapi.MediaPurposeProductImage,
	}
	upload, err := svc.CreatePresignedUpload(context.Background(), req, 7)
	if err != nil {
		t.Fatalf("CreatePresignedUpload: %v", err)
	}
	if upload.UploadMethod != "PUT" {
		t.Fatalf("upload_method = %q, want PUT", upload.UploadMethod)
	}
	if upload.MaxSizeBytes != MaxProductImageSizeBytes {
		t.Fatalf("max_size_bytes = %d, want %d", upload.MaxSizeBytes, MaxProductImageSizeBytes)
	}
	if upload.RequiredHeaders == nil || (*upload.RequiredHeaders)["Content-Type"] != "image/jpeg" {
		t.Fatalf("expected required_headers to force Content-Type, got %+v", upload.RequiredHeaders)
	}
	if upload.ObjectKey == "" || upload.UploadUrl == "" {
		t.Fatalf("expected a populated object_key/upload_url, got %+v", upload)
	}

	// The pending-upload record must actually be recorded, so a later
	// ConfirmMedia call for this exact object_key can succeed.
	exists, err := svc.Pending.Exists(context.Background(), pendingKey(upload.ObjectKey)).Result()
	if err != nil || exists == 0 {
		t.Fatalf("expected a pending record for %q, exists=%d err=%v", upload.ObjectKey, exists, err)
	}
}

func TestService_CreatePresignedUpload_RejectsUnknownPurpose(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, nil)

	_, err := svc.CreatePresignedUpload(context.Background(), openapi.PresignUploadRequest{
		ContentType: "image/jpeg", SizeBytes: 1024, Purpose: "banner",
	}, 1)

	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "purpose" {
		t.Fatalf("err = %v, want a *ValidationError on field=purpose", err)
	}
}

func TestService_CreatePresignedUpload_RejectsDisallowedContentType(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, nil)

	_, err := svc.CreatePresignedUpload(context.Background(), openapi.PresignUploadRequest{
		ContentType: "image/gif", SizeBytes: 1024, Purpose: openapi.MediaPurposeProductImage,
	}, 1)

	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "content_type" {
		t.Fatalf("err = %v, want a *ValidationError on field=content_type", err)
	}
}

func TestService_CreatePresignedUpload_RejectsOversizedFile(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, nil)

	_, err := svc.CreatePresignedUpload(context.Background(), openapi.PresignUploadRequest{
		ContentType: "image/jpeg", SizeBytes: MaxProductImageSizeBytes + 1, Purpose: openapi.MediaPurposeProductImage,
	}, 1)

	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "size_bytes" {
		t.Fatalf("err = %v, want a *ValidationError on field=size_bytes", err)
	}
}

func TestService_ConfirmMedia_Success(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store, &fakePresigner{url: mustParseURL("https://media.example.com/tgshop-media/product_image/abc.jpg")},
		&fakeStatObjecter{info: minio.ObjectInfo{Size: 2048, ContentType: "image/jpeg"}})

	upload, err := svc.CreatePresignedUpload(context.Background(), openapi.PresignUploadRequest{
		ContentType: "image/jpeg", SizeBytes: 2048, Purpose: openapi.MediaPurposeProductImage,
	}, 1)
	if err != nil {
		t.Fatalf("CreatePresignedUpload: %v", err)
	}

	width := 800
	m, err := svc.ConfirmMedia(context.Background(), openapi.ConfirmMediaRequest{ObjectKey: upload.ObjectKey, Width: &width})
	if err != nil {
		t.Fatalf("ConfirmMedia: %v", err)
	}
	if m.SizeBytes != 2048 || m.ContentType != "image/jpeg" || m.Width == nil || *m.Width != 800 {
		t.Fatalf("unexpected media: %+v", m)
	}
	if m.Url != "https://media.example.com/tgshop-media/"+upload.ObjectKey {
		t.Fatalf("url = %q, want the public path-style URL", m.Url)
	}

	// The pending record must be consumed on success.
	exists, err := svc.Pending.Exists(context.Background(), pendingKey(upload.ObjectKey)).Result()
	if err != nil || exists != 0 {
		t.Fatalf("expected the pending record to be deleted after confirm, exists=%d err=%v", exists, err)
	}
}

func TestService_ConfirmMedia_NotIssuedReturns404Sentinel(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, &fakeStatObjecter{})

	_, err := svc.ConfirmMedia(context.Background(), openapi.ConfirmMediaRequest{ObjectKey: "product_image/never-issued.jpg"})
	if !errors.Is(err, ErrNotIssued) {
		t.Fatalf("err = %v, want ErrNotIssued", err)
	}
}

func TestService_ConfirmMedia_ObjectMissingFromBucket(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{url: mustParseURL("https://media.example.com/x")},
		&fakeStatObjecter{err: noSuchKeyErr()})

	upload, err := svc.CreatePresignedUpload(context.Background(), openapi.PresignUploadRequest{
		ContentType: "image/png", SizeBytes: 100, Purpose: openapi.MediaPurposePostCover,
	}, 1)
	if err != nil {
		t.Fatalf("CreatePresignedUpload: %v", err)
	}

	_, err = svc.ConfirmMedia(context.Background(), openapi.ConfirmMediaRequest{ObjectKey: upload.ObjectKey})
	if !errors.Is(err, ErrObjectMissing) {
		t.Fatalf("err = %v, want ErrObjectMissing", err)
	}
}

func TestService_ConfirmMedia_RejectsOversizedActualObject(t *testing.T) {
	// SEC-001 regression: the *declared* size_bytes passed
	// CreatePresignedUpload's own limit check, but the object that actually
	// landed in the bucket (as reported by StatObject) exceeds the
	// purpose's limit — ConfirmMedia must catch this, since MinIO's
	// presigned PUT enforces no server-side size policy on its own.
	store := newFakeStore()
	svc := newTestService(t, store, &fakePresigner{url: mustParseURL("https://media.example.com/x")},
		&fakeStatObjecter{info: minio.ObjectInfo{Size: MaxProductImageSizeBytes + 1, ContentType: "image/jpeg"}})

	upload, err := svc.CreatePresignedUpload(context.Background(), openapi.PresignUploadRequest{
		ContentType: "image/jpeg", SizeBytes: 100, Purpose: openapi.MediaPurposeProductImage,
	}, 1)
	if err != nil {
		t.Fatalf("CreatePresignedUpload: %v", err)
	}

	_, err = svc.ConfirmMedia(context.Background(), openapi.ConfirmMediaRequest{ObjectKey: upload.ObjectKey})
	if !errors.Is(err, ErrUploadViolatesDeclaredLimits) {
		t.Fatalf("err = %v, want ErrUploadViolatesDeclaredLimits", err)
	}

	// The pending record must be deleted on rejection, forcing a re-presign
	// rather than allowing a second confirm attempt against the same
	// object_key.
	exists, err := svc.Pending.Exists(context.Background(), pendingKey(upload.ObjectKey)).Result()
	if err != nil || exists != 0 {
		t.Fatalf("expected the pending record to be deleted after rejection, exists=%d err=%v", exists, err)
	}

	// The rejected object_key must not have been registered as media.
	registered, err := store.ObjectKeyExists(context.Background(), upload.ObjectKey)
	if err != nil || registered {
		t.Fatalf("expected no media row to be created for a rejected upload, registered=%v err=%v", registered, err)
	}
}

func TestService_ConfirmMedia_RejectsContentTypeMismatch(t *testing.T) {
	// SEC-001 regression: the client declared image/jpeg at presign time
	// (allowlist-checked then), but the object actually stored in the
	// bucket is image/webp — a declared-jpeg-but-uploaded-webp swap.
	// ConfirmMedia must reject this even though image/webp is itself an
	// allowed content type in general.
	store := newFakeStore()
	svc := newTestService(t, store, &fakePresigner{url: mustParseURL("https://media.example.com/x")},
		&fakeStatObjecter{info: minio.ObjectInfo{Size: 100, ContentType: "image/webp"}})

	upload, err := svc.CreatePresignedUpload(context.Background(), openapi.PresignUploadRequest{
		ContentType: "image/jpeg", SizeBytes: 100, Purpose: openapi.MediaPurposeProductImage,
	}, 1)
	if err != nil {
		t.Fatalf("CreatePresignedUpload: %v", err)
	}

	_, err = svc.ConfirmMedia(context.Background(), openapi.ConfirmMediaRequest{ObjectKey: upload.ObjectKey})
	if !errors.Is(err, ErrUploadViolatesDeclaredLimits) {
		t.Fatalf("err = %v, want ErrUploadViolatesDeclaredLimits", err)
	}

	exists, err := svc.Pending.Exists(context.Background(), pendingKey(upload.ObjectKey)).Result()
	if err != nil || exists != 0 {
		t.Fatalf("expected the pending record to be deleted after rejection, exists=%d err=%v", exists, err)
	}
}

func TestService_ConfirmMedia_AlreadyConfirmedReturns409(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store, &fakePresigner{url: mustParseURL("https://media.example.com/x")},
		&fakeStatObjecter{info: minio.ObjectInfo{Size: 10, ContentType: "image/png"}})

	upload, err := svc.CreatePresignedUpload(context.Background(), openapi.PresignUploadRequest{
		ContentType: "image/png", SizeBytes: 10, Purpose: openapi.MediaPurposePostCover,
	}, 1)
	if err != nil {
		t.Fatalf("CreatePresignedUpload: %v", err)
	}
	if _, err := store.InsertMedia(context.Background(), InsertMediaParams{Bucket: "tgshop-media", ObjectKey: upload.ObjectKey, ContentType: "image/png", SizeBytes: 10}); err != nil {
		t.Fatalf("seed existing media: %v", err)
	}

	// Re-issue the pending record (InsertMedia above bypassed ConfirmMedia,
	// so the original pending record from CreatePresignedUpload is still
	// there — this reproduces "someone else already confirmed this key".
	_, err = svc.ConfirmMedia(context.Background(), openapi.ConfirmMediaRequest{ObjectKey: upload.ObjectKey})
	if !errors.Is(err, ErrAlreadyConfirmed) {
		t.Fatalf("err = %v, want ErrAlreadyConfirmed", err)
	}
}

func TestService_GetMedia_NotFound(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, &fakeStatObjecter{})

	_, err := svc.GetMedia(context.Background(), 999)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestService_GetMedia_Success(t *testing.T) {
	store := newFakeStore()
	rec, err := store.InsertMedia(context.Background(), InsertMediaParams{Bucket: "tgshop-media", ObjectKey: "product_image/x.jpg", ContentType: "image/jpeg", SizeBytes: 5})
	if err != nil {
		t.Fatalf("seed media: %v", err)
	}
	svc := newTestService(t, store, &fakePresigner{}, &fakeStatObjecter{})

	m, err := svc.GetMedia(context.Background(), rec.ID)
	if err != nil {
		t.Fatalf("GetMedia: %v", err)
	}
	if m.Id != rec.ID || m.ObjectKey != "product_image/x.jpg" {
		t.Fatalf("unexpected media: %+v", m)
	}
}
