package content

import (
	"context"
	"sort"
	"strconv"
	"time"
)

// fakeStore is an in-memory Store used by service_test.go and
// handlers_test.go so business-logic and HTTP-layer coverage doesn't require
// a live Postgres connection, mirroring internal/auth and internal/catalog's
// own fakeStore convention. The real SQL is exercised separately in
// repo_integration_test.go.
type fakeStore struct {
	posts []PostRecord
}

func newFakeStore() *fakeStore {
	return &fakeStore{}
}

var _ Store = (*fakeStore)(nil)

// published mirrors repo.go's `published_at IS NOT NULL AND published_at <=
// now()` predicate — a scheduled-but-not-yet-live post is treated the same
// as a draft.
func published(p PostRecord) bool {
	return p.PublishedAt != nil && !p.PublishedAt.After(time.Now())
}

func (f *fakeStore) ListPosts(_ context.Context, filt PostFilter) ([]PostRecord, int, error) {
	var matched []PostRecord
	for _, p := range f.posts {
		if published(p) {
			matched = append(matched, p)
		}
	}

	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		var less bool
		if !a.PublishedAt.Equal(*b.PublishedAt) {
			less = a.PublishedAt.Before(*b.PublishedAt)
		} else {
			return a.ID < b.ID
		}
		if filt.SortDesc {
			return !less
		}
		return less
	})

	total := len(matched)
	page := paginate(matched, filt.Page, filt.Limit)
	return page, total, nil
}

func (f *fakeStore) GetPostByIDOrSlug(_ context.Context, idOrSlug string) (*PostRecord, error) {
	for _, p := range f.posts {
		if !published(p) {
			continue
		}
		if id, err := strconv.ParseInt(idOrSlug, 10, 64); err == nil {
			if p.ID == id {
				cp := p
				return &cp, nil
			}
			continue
		}
		if p.Slug == idOrSlug {
			cp := p
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func paginate[T any](items []T, page, limit int) []T {
	if page < 1 {
		page = 1
	}
	start := (page - 1) * limit
	if start >= len(items) {
		return []T{}
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	return items[start:end]
}
