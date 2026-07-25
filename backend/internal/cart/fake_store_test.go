package cart

import "context"

// fakeProductStore is an in-memory ProductStore used by service_test.go and
// handlers_test.go so business-logic and HTTP-layer coverage doesn't
// require a live Postgres connection — same rationale as
// internal/catalog/fake_store_test.go. The SQL itself is exercised for real
// separately (see repo_integration_test.go).
type fakeProductStore struct {
	products map[int64]ProductSnapshot
}

func newFakeProductStore() *fakeProductStore {
	return &fakeProductStore{products: map[int64]ProductSnapshot{}}
}

var _ ProductStore = (*fakeProductStore)(nil)

func (f *fakeProductStore) GetProductSnapshots(_ context.Context, ids []int64) (map[int64]ProductSnapshot, error) {
	out := map[int64]ProductSnapshot{}
	for _, id := range ids {
		if p, ok := f.products[id]; ok {
			out[id] = p
		}
	}
	return out, nil
}
