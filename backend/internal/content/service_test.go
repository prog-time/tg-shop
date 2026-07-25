package content

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/prog-time/tg-shop/backend/internal/catalog"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

func ptr[T any](v T) *T { return &v }

func seedPost(store *fakeStore, id int64, title, slug, body string, publishedAt *time.Time, cover *catalog.MediaRecord) PostRecord {
	p := PostRecord{
		ID: id, Title: title, Slug: slug, Body: body, PublishedAt: publishedAt,
		CoverImage: cover, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	store.posts = append(store.posts, p)
	return p
}

func newTestService(store *fakeStore) *Service {
	return &Service{Repo: store, PublicMediaBaseURL: "https://media.example.com"}
}

func TestService_ListPosts_ExcludesDraftsAndFuturePosts(t *testing.T) {
	store := newFakeStore()
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(time.Hour)
	seedPost(store, 1, "Published", "published", "body", &past, nil)
	seedPost(store, 2, "Draft", "draft", "body", nil, nil)
	seedPost(store, 3, "Scheduled", "scheduled", "body", &future, nil)
	svc := newTestService(store)

	result, err := svc.ListPosts(context.Background(), openapi.ListPostsParams{})
	if err != nil {
		t.Fatalf("ListPosts: %v", err)
	}
	if len(result.Items) != 1 || result.Items[0].Slug != "published" {
		t.Fatalf("expected only the published post, got %+v", result.Items)
	}
}

func TestService_ListPosts_DefaultSortIsPublishedAtDescending(t *testing.T) {
	store := newFakeStore()
	older := time.Now().Add(-2 * time.Hour)
	newer := time.Now().Add(-time.Hour)
	seedPost(store, 1, "Older", "older", "body", &older, nil)
	seedPost(store, 2, "Newer", "newer", "body", &newer, nil)
	svc := newTestService(store)

	result, err := svc.ListPosts(context.Background(), openapi.ListPostsParams{})
	if err != nil {
		t.Fatalf("ListPosts: %v", err)
	}
	if len(result.Items) != 2 || result.Items[0].Slug != "newer" || result.Items[1].Slug != "older" {
		t.Fatalf("expected newest-first order, got %+v", result.Items)
	}
}

func TestService_ListPosts_PaginationMeta(t *testing.T) {
	store := newFakeStore()
	now := time.Now()
	for i := int64(1); i <= 5; i++ {
		ts := now.Add(-time.Duration(i) * time.Minute)
		seedPost(store, i, "Post", "post-"+string(rune('a'+i)), "body", &ts, nil)
	}
	svc := newTestService(store)

	result, err := svc.ListPosts(context.Background(), openapi.ListPostsParams{Page: ptr(2), Limit: ptr(2)})
	if err != nil {
		t.Fatalf("ListPosts: %v", err)
	}
	if len(result.Items) != 2 {
		t.Fatalf("expected 2 items on page 2, got %d", len(result.Items))
	}
	if result.Meta.Total != 5 || result.Meta.TotalPages != 3 {
		t.Fatalf("unexpected pagination meta: %+v", result.Meta)
	}
}

func TestService_ListPosts_CoverImageResolvedToURL(t *testing.T) {
	store := newFakeStore()
	past := time.Now().Add(-time.Hour)
	seedPost(store, 1, "With Cover", "with-cover", "body", &past, &catalog.MediaRecord{ID: 9, Bucket: "b", ObjectKey: "cover.jpg"})
	svc := newTestService(store)

	result, err := svc.ListPosts(context.Background(), openapi.ListPostsParams{})
	if err != nil {
		t.Fatalf("ListPosts: %v", err)
	}
	if len(result.Items) != 1 || result.Items[0].CoverImage == nil {
		t.Fatalf("expected a resolved cover image, got %+v", result.Items)
	}
	if result.Items[0].CoverImage.Url != "https://media.example.com/b/cover.jpg" {
		t.Fatalf("unexpected cover image URL: %s", result.Items[0].CoverImage.Url)
	}
}

func TestService_GetPost_Found(t *testing.T) {
	store := newFakeStore()
	past := time.Now().Add(-time.Hour)
	seedPost(store, 1, "Hello", "hello", "<p>hi</p>", &past, nil)
	svc := newTestService(store)

	p, err := svc.GetPost(context.Background(), "hello")
	if err != nil {
		t.Fatalf("GetPost: %v", err)
	}
	if p.Slug != "hello" || p.BodyHtml != "<p>hi</p>" {
		t.Fatalf("unexpected post: %+v", p)
	}
}

func TestService_GetPost_DraftReturnsErrNotFound(t *testing.T) {
	store := newFakeStore()
	seedPost(store, 1, "Draft", "draft", "body", nil, nil)
	svc := newTestService(store)

	_, err := svc.GetPost(context.Background(), "draft")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound (drafts must be indistinguishable from missing)", err)
	}
}

func TestService_GetPost_NotFoundReturnsErrNotFound(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(store)

	_, err := svc.GetPost(context.Background(), "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

// --- caching (miniredis) ----------------------------------------------------

type countingStore struct {
	*fakeStore
	getPostCalls int
}

func (c *countingStore) GetPostByIDOrSlug(ctx context.Context, idOrSlug string) (*PostRecord, error) {
	c.getPostCalls++
	return c.fakeStore.GetPostByIDOrSlug(ctx, idOrSlug)
}

func TestService_GetPost_SecondIdenticalCallHitsCache(t *testing.T) {
	inner := newFakeStore()
	past := time.Now().Add(-time.Hour)
	seedPost(inner, 1, "Hello", "hello", "body", &past, nil)
	store := &countingStore{fakeStore: inner}

	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	svc := &Service{Repo: store, Cache: client, CacheTTL: time.Minute}

	if _, err := svc.GetPost(context.Background(), "hello"); err != nil {
		t.Fatalf("GetPost (1st): %v", err)
	}
	if _, err := svc.GetPost(context.Background(), "hello"); err != nil {
		t.Fatalf("GetPost (2nd): %v", err)
	}
	if store.getPostCalls != 1 {
		t.Fatalf("expected the repo to be hit exactly once (2nd call served from cache), got %d calls", store.getPostCalls)
	}
}
