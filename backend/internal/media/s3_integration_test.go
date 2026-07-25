package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/minio/minio-go/v7"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// TestS3_Integration exercises the real presign-then-PUT-then-StatObject
// round trip against a live MinIO server — the one piece of this package's
// behavior fakePresigner/fakeStatObjecter (see fake_s3_test.go) cannot
// stand in for: whether a URL minio-go presigns against S3_PUBLIC_URL is
// actually usable by a plain net/http PUT the way a browser would use it,
// and whether StatObject really reports the just-uploaded object back.
//
// Gated behind TEST_MINIO_ENDPOINT, mirroring TEST_DATABASE_URL's pattern
// elsewhere in this codebase: spin up a throwaway `minio/minio` container
// (`server /data`, health-checked on `/minio/health/live`), point
// TEST_MINIO_ENDPOINT/TEST_MINIO_ACCESS_KEY/TEST_MINIO_SECRET_KEY at it,
// `go test`, then tear it down. Verification procedure used for this change:
//
//	docker run -d --rm -p 19000:9000 --name tgshop-media-it \
//	  -e MINIO_ROOT_USER=tgshopit -e MINIO_ROOT_PASSWORD=tgshopit123 \
//	  minio/minio server /data
//	TEST_MINIO_ENDPOINT=localhost:19000 \
//	TEST_MINIO_ACCESS_KEY=tgshopit TEST_MINIO_SECRET_KEY=tgshopit123 \
//	  go test ./internal/media/... -run TestS3_Integration -v
//	docker stop tgshop-media-it
func TestS3_Integration(t *testing.T) {
	endpoint := os.Getenv("TEST_MINIO_ENDPOINT")
	if endpoint == "" {
		t.Skip("TEST_MINIO_ENDPOINT not set; skipping live-MinIO test (see doc comment)")
	}
	accessKey := os.Getenv("TEST_MINIO_ACCESS_KEY")
	secretKey := os.Getenv("TEST_MINIO_SECRET_KEY")
	bucket := "tgshop-media-it"

	cfg := S3Config{
		// The test container is reachable at the same address from both
		// "public" and "internal" sides — real deployments differ
		// (S3_PUBLIC_URL vs. S3_ENDPOINT), but this test's whole point is
		// verifying the presign-then-PUT-then-stat mechanics, which don't
		// depend on the two addresses actually differing.
		PublicEndpoint:   "http://" + endpoint,
		InternalEndpoint: "http://" + endpoint,
		Region:           "us-east-1",
		AccessKey:        accessKey,
		SecretKey:        secretKey,
		UsePathStyle:     true,
	}

	publicClient, err := NewPublicClient(cfg)
	if err != nil {
		t.Fatalf("NewPublicClient: %v", err)
	}
	internalClient, err := NewInternalClient(cfg)
	if err != nil {
		t.Fatalf("NewInternalClient: %v", err)
	}

	ctx := context.Background()
	exists, err := internalClient.BucketExists(ctx, bucket)
	if err != nil {
		t.Fatalf("BucketExists: %v", err)
	}
	if !exists {
		if err := internalClient.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
			t.Fatalf("MakeBucket: %v", err)
		}
	}

	objectKey := NewObjectKey("product_image", "image/jpeg")
	t.Cleanup(func() { _ = internalClient.RemoveObject(ctx, bucket, objectKey, minio.RemoveObjectOptions{}) })

	uploadURL, err := publicClient.PresignedPutObject(ctx, bucket, objectKey, PresignedUploadTTL)
	if err != nil {
		t.Fatalf("PresignedPutObject: %v", err)
	}

	payload := []byte("integration-test-image-bytes")
	req, err := http.NewRequest(http.MethodPut, uploadURL.String(), bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build PUT request: %v", err)
	}
	req.Header.Set("Content-Type", "image/jpeg")
	req.ContentLength = int64(len(payload))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT to presigned URL: %v", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("PUT to presigned URL: status = %d, want 2xx", resp.StatusCode)
	}

	info, err := internalClient.StatObject(ctx, bucket, objectKey, minio.StatObjectOptions{})
	if err != nil {
		t.Fatalf("StatObject: %v", err)
	}
	if info.Size != int64(len(payload)) {
		t.Fatalf("stat size = %d, want %d", info.Size, len(payload))
	}

	if _, err := internalClient.StatObject(ctx, bucket, "never-uploaded/x.jpg", minio.StatObjectOptions{}); err == nil {
		t.Fatalf("expected StatObject on a missing key to fail")
	} else if minio.ToErrorResponse(err).Code != "NoSuchKey" {
		t.Fatalf("StatObject(missing) error code = %q, want NoSuchKey", minio.ToErrorResponse(err).Code)
	}
}

// TestS3_Integration_ConfirmMediaRejectsActualContentTypeMismatch is SEC-001's
// strongest proof: it drives the full Service.ConfirmMedia path (not just the
// raw minio-go calls TestS3_Integration exercises) against a live MinIO
// server, PUTting a body with a Content-Type header that deliberately
// differs from what was declared at presign time — exactly the
// declared-jpeg-but-uploaded-webp swap SEC-001 describes. Gated behind the
// same TEST_MINIO_ENDPOINT as TestS3_Integration; see that test's doc comment
// for the setup procedure.
func TestS3_Integration_ConfirmMediaRejectsActualContentTypeMismatch(t *testing.T) {
	endpoint := os.Getenv("TEST_MINIO_ENDPOINT")
	if endpoint == "" {
		t.Skip("TEST_MINIO_ENDPOINT not set; skipping live-MinIO test (see TestS3_Integration's doc comment)")
	}
	accessKey := os.Getenv("TEST_MINIO_ACCESS_KEY")
	secretKey := os.Getenv("TEST_MINIO_SECRET_KEY")
	bucket := "tgshop-media-it"

	cfg := S3Config{
		PublicEndpoint:   "http://" + endpoint,
		InternalEndpoint: "http://" + endpoint,
		Region:           "us-east-1",
		AccessKey:        accessKey,
		SecretKey:        secretKey,
		UsePathStyle:     true,
	}

	publicClient, err := NewPublicClient(cfg)
	if err != nil {
		t.Fatalf("NewPublicClient: %v", err)
	}
	internalClient, err := NewInternalClient(cfg)
	if err != nil {
		t.Fatalf("NewInternalClient: %v", err)
	}

	ctx := context.Background()
	exists, err := internalClient.BucketExists(ctx, bucket)
	if err != nil {
		t.Fatalf("BucketExists: %v", err)
	}
	if !exists {
		if err := internalClient.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
			t.Fatalf("MakeBucket: %v", err)
		}
	}

	svc := &Service{
		Repo:          newFakeStore(),
		PublicS3:      publicClient,
		InternalS3:    internalClient,
		Bucket:        bucket,
		PublicBaseURL: "https://media.example.com",
		Pending:       newTestRedis(t),
	}

	upload, err := svc.CreatePresignedUpload(ctx, openapi.PresignUploadRequest{
		ContentType: "image/jpeg", SizeBytes: 100, Purpose: openapi.MediaPurposeProductImage,
	}, 1)
	if err != nil {
		t.Fatalf("CreatePresignedUpload: %v", err)
	}
	t.Cleanup(func() { _ = internalClient.RemoveObject(ctx, bucket, upload.ObjectKey, minio.RemoveObjectOptions{}) })

	// Deliberately PUT with a different Content-Type than what was declared
	// (and allowlist-checked) at presign time.
	payload := []byte("integration-test-image-bytes-but-actually-webp")
	req, err := http.NewRequest(http.MethodPut, upload.UploadUrl, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build PUT request: %v", err)
	}
	req.Header.Set("Content-Type", "image/webp")
	req.ContentLength = int64(len(payload))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT to presigned URL: %v", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("PUT to presigned URL: status = %d, want 2xx", resp.StatusCode)
	}

	_, err = svc.ConfirmMedia(ctx, openapi.ConfirmMediaRequest{ObjectKey: upload.ObjectKey})
	if !errors.Is(err, ErrUploadViolatesDeclaredLimits) {
		t.Fatalf("ConfirmMedia err = %v, want ErrUploadViolatesDeclaredLimits", err)
	}
}
