package media

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config is the subset of config.Config the Media Module needs to build
// both S3 clients Service depends on.
type S3Config struct {
	// PublicEndpoint is config.Config.S3PublicURL. Presigned upload URLs are
	// signed against this address, never InternalEndpoint, per
	// docs/architecture.md: "Presigned URL подписывается от публичного
	// адреса... Подпись S3 включает заголовок Host: подписав внутренним
	// адресом, браузер получит SignatureDoesNotMatch."
	PublicEndpoint string
	// InternalEndpoint is config.Config.S3Endpoint — the docker-network
	// address, unreachable from a browser. Used only for server-side
	// verification (StatObject in Service.ConfirmMedia).
	InternalEndpoint string
	Region           string
	AccessKey        string
	SecretKey        string
	// UsePathStyle forces bucket-in-path addressing
	// (`{host}/{bucket}/{key}`) rather than virtual-host style
	// (`{bucket}.{host}/{key}`) — required for MinIO and most S3-compatible
	// providers. config.Config.S3UsePathStyle defaults to true (see
	// .env.example).
	UsePathStyle bool
}

// splitEndpoint separates a config URL — which may or may not carry a
// scheme, matching S3_ENDPOINT/S3_PUBLIC_URL's documented examples in
// .env.example/docker-compose.yml ("http://storage:9000",
// "https://s3.yandexcloud.net") — into the bare host[:port] minio.New wants
// plus whether the connection should use TLS.
func splitEndpoint(raw string) (host string, secure bool, err error) {
	if raw == "" {
		return "", false, fmt.Errorf("empty S3 endpoint")
	}
	if !strings.Contains(raw, "://") {
		// No scheme: treat the value as already a bare host and default to
		// plaintext. Every configured value in this project's own
		// docker-compose.yml carries an explicit scheme, but a bare
		// "storage:9000" is accepted defensively rather than rejected.
		return raw, false, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false, fmt.Errorf("parse S3 endpoint %q: %w", raw, err)
	}
	if u.Host == "" {
		return "", false, fmt.Errorf("S3 endpoint %q has no host", raw)
	}
	return u.Host, u.Scheme == "https", nil
}

func newClient(endpoint string, cfg S3Config) (*minio.Client, error) {
	host, secure, err := splitEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	lookup := minio.BucketLookupAuto
	if cfg.UsePathStyle {
		lookup = minio.BucketLookupPath
	}
	client, err := minio.New(host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       secure,
		Region:       cfg.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, fmt.Errorf("new S3 client for %q: %w", endpoint, err)
	}
	return client, nil
}

// NewPublicClient builds the S3 client used to sign upload URLs handed to
// the browser — see S3Config.PublicEndpoint's doc comment.
func NewPublicClient(cfg S3Config) (*minio.Client, error) {
	return newClient(cfg.PublicEndpoint, cfg)
}

// NewInternalClient builds the S3 client used for server-side verification
// — see S3Config.InternalEndpoint's doc comment.
func NewInternalClient(cfg S3Config) (*minio.Client, error) {
	return newClient(cfg.InternalEndpoint, cfg)
}
