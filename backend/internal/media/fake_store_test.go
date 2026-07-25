package media

import (
	"context"
	"sync"
	"time"
)

// fakeStore is an in-memory Store used by service_test.go and
// handlers_test.go so business-logic and HTTP-layer coverage doesn't
// require a live Postgres connection — same rationale as
// internal/catalog/fake_store_test.go. The SQL itself is exercised for real
// separately (see repo_integration_test.go).
type fakeStore struct {
	mu     sync.Mutex
	nextID int64
	byKey  map[string]*Record
	byID   map[int64]*Record
}

func newFakeStore() *fakeStore {
	return &fakeStore{byKey: map[string]*Record{}, byID: map[int64]*Record{}}
}

var _ Store = (*fakeStore)(nil)

func (f *fakeStore) ObjectKeyExists(_ context.Context, objectKey string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.byKey[objectKey]
	return ok, nil
}

func (f *fakeStore) InsertMedia(_ context.Context, p InsertMediaParams) (*Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.byKey[p.ObjectKey]; ok {
		return nil, ErrAlreadyExists
	}
	f.nextID++
	rec := &Record{
		ID: f.nextID, Bucket: p.Bucket, ObjectKey: p.ObjectKey, ContentType: p.ContentType,
		SizeBytes: p.SizeBytes, Width: p.Width, Height: p.Height, CreatedAt: time.Now(),
	}
	f.byKey[p.ObjectKey] = rec
	f.byID[rec.ID] = rec
	return rec, nil
}

func (f *fakeStore) GetMediaByID(_ context.Context, id int64) (*Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *rec
	return &cp, nil
}
