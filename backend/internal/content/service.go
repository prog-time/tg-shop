package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// DefaultCacheTTL mirrors catalog.DefaultCacheTTL's reasoning exactly (see
// that constant's doc comment): this task (issue #6) is read-only, so there
// is nothing to invalidate on write yet. 60s bounds staleness once the
// not-yet-started admin content-write task exists to make a post visible
// (or a draft need to disappear) sooner than "eventually, within a minute".
//
// IMPORTANT: once posts gain a write path, it MUST add active invalidation
// (DEL the affected keys / a pattern SCAN+DEL over "cache:content:*") on
// every publish/unpublish/edit, rather than relying on this TTL alone — see
// docs/architecture.md's Redis rule.
const DefaultCacheTTL = 60 * time.Second

// Service implements the Content Module's business logic for posts:
// parameter normalization, cache-aside reads, and assembling the generated
// openapi.Post wire type from Store records. HTTP decoding/encoding lives in
// handlers.go; Service never touches net/http.
type Service struct {
	Repo Store

	// Cache is optional: a nil Cache disables caching entirely (every read
	// falls through to Repo) rather than erroring — Redis is cache-only per
	// docs/architecture.md, never a source of truth, so an outage (or a test
	// that leaves this nil) must degrade to "always compute from Postgres".
	Cache *redis.Client

	// PublicMediaBaseURL is config.Config.S3PublicURL, used to resolve a
	// post's cover image into a read URL — see catalog/media.go.
	PublicMediaBaseURL string

	// CacheTTL overrides DefaultCacheTTL when set (tests use a short TTL or
	// leave Cache nil entirely).
	CacheTTL time.Duration
}

func (s *Service) ttl() time.Duration {
	if s.CacheTTL > 0 {
		return s.CacheTTL
	}
	return DefaultCacheTTL
}

func (s *Service) cacheGet(ctx context.Context, key string, dst any) bool {
	if s.Cache == nil {
		return false
	}
	raw, err := s.Cache.Get(ctx, key).Bytes()
	if err != nil {
		return false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false
	}
	return true
}

// cacheSet is best-effort: a write failure never fails the request.
func (s *Service) cacheSet(ctx context.Context, key string, v any) {
	if s.Cache == nil {
		return
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = s.Cache.Set(ctx, key, raw, s.ttl()).Err()
}

func cacheKey(parts ...string) string {
	return "cache:content:" + strings.Join(parts, ":")
}

// PostListResult is ListPosts' return shape: the wire items plus pagination
// meta, cached together so a cache hit needs no further work.
type PostListResult struct {
	Items []openapi.Post
	Meta  openapi.PaginationMeta
}

// ListPosts implements GET /posts. The contract documents only one allowed
// sort field (`published_at`, docs/api/openapi.yaml) and the storefront
// always wants newest-first, so — unlike catalog.ListProducts — there is no
// unrecognized-sort 400 to produce here; any `sort` value that isn't
// recognized is silently ignored in favor of the default, matching
// catalog.ListCategories' leniency rather than catalog.ListProducts'
// strictness (listPosts has no documented 400 response at all).
func (s *Service) ListPosts(ctx context.Context, params openapi.ListPostsParams) (*PostListResult, error) {
	f := PostFilter{
		Page:     httpx.NormalizePage(params.Page),
		Limit:    httpx.NormalizeLimit(params.Limit),
		SortDesc: true,
	}
	if params.Sort != nil {
		for _, tok := range strings.Split(*params.Sort, ",") {
			tok = strings.TrimSpace(tok)
			desc := false
			if strings.HasPrefix(tok, "-") {
				desc = true
				tok = tok[1:]
			}
			if tok == "published_at" {
				f.SortDesc = desc
				break
			}
		}
	}

	key := cacheKey("posts", fmt.Sprintf("page=%d|limit=%d|desc=%t", f.Page, f.Limit, f.SortDesc))
	var cached PostListResult
	if s.cacheGet(ctx, key, &cached) {
		return &cached, nil
	}

	records, total, err := s.Repo.ListPosts(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("list posts: %w", err)
	}

	items := make([]openapi.Post, 0, len(records))
	for _, rec := range records {
		items = append(items, postToWire(rec, s.PublicMediaBaseURL))
	}

	result := &PostListResult{
		Items: items,
		Meta: openapi.PaginationMeta{
			Page: f.Page, Limit: f.Limit, Total: total, TotalPages: httpx.TotalPages(total, f.Limit),
		},
	}
	s.cacheSet(ctx, key, result)
	return result, nil
}

// GetPost implements GET /posts/{postId}.
func (s *Service) GetPost(ctx context.Context, idOrSlug string) (*openapi.Post, error) {
	key := cacheKey("post", idOrSlug)
	var cached openapi.Post
	if s.cacheGet(ctx, key, &cached) {
		return &cached, nil
	}

	p, err := s.Repo.GetPostByIDOrSlug(ctx, idOrSlug)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get post: %w", err)
	}

	wire := postToWire(*p, s.PublicMediaBaseURL)
	s.cacheSet(ctx, key, wire)
	return &wire, nil
}
