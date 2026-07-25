package media

import (
	"context"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
)

// fakePresigner and fakeStatObjecter satisfy Presigner/StatObjecter without
// a live MinIO server, so service_test.go/handlers_test.go can exercise
// CreatePresignedUpload/ConfirmMedia's business logic in isolation. The real
// SQL/S3 interaction is exercised separately — see repo_integration_test.go
// (Postgres, always runs when TEST_DATABASE_URL is set) and
// s3_integration_test.go (MinIO, gated behind TEST_MINIO_ENDPOINT).
type fakePresigner struct {
	url *url.URL
	err error
}

func (f *fakePresigner) PresignedPutObject(_ context.Context, _, _ string, _ time.Duration) (*url.URL, error) {
	return f.url, f.err
}

type fakeStatObjecter struct {
	info minio.ObjectInfo
	err  error
}

func (f *fakeStatObjecter) StatObject(_ context.Context, _, _ string, _ minio.StatObjectOptions) (minio.ObjectInfo, error) {
	return f.info, f.err
}

// noSuchKeyErr builds the error minio-go returns for a StatObject miss,
// matching what Service.ConfirmMedia detects via minio.ToErrorResponse.
func noSuchKeyErr() error {
	return minio.ErrorResponse{Code: "NoSuchKey", Message: "The specified key does not exist."}
}

func mustParseURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		panic(err)
	}
	return u
}
