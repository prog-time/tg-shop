package delivery

import (
	"context"
	"errors"
	"sort"
	"sync"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// fakeStore is an in-memory Store used by service_test.go and
// handlers_test.go so business-logic coverage (the free-over-threshold
// rule, pagination, active-only filtering) doesn't require a live database.
// It mirrors the semantics of Repo's actual SQL (see repo.go and
// repo_integration_test.go, which exercises that SQL for real).
type fakeStore struct {
	mu      sync.Mutex
	methods map[int64]MethodRecord
}

func newFakeStore() *fakeStore {
	return &fakeStore{methods: map[int64]MethodRecord{}}
}

func (f *fakeStore) add(m MethodRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.methods[m.ID] = m
}

func (f *fakeStore) ListActive(_ context.Context, flt Filter) ([]MethodRecord, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var active []MethodRecord
	for _, m := range f.methods {
		if m.IsActive {
			active = append(active, m)
		}
	}
	sort.Slice(active, func(i, j int) bool { return active[i].ID < active[j].ID })

	total := len(active)
	start := (flt.Page - 1) * flt.Limit
	if start < 0 || start > total {
		start = total
	}
	end := start + flt.Limit
	if end > total {
		end = total
	}
	return active[start:end], total, nil
}

func (f *fakeStore) GetActiveByID(_ context.Context, id int64) (*MethodRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.methods[id]
	if !ok || !m.IsActive {
		return nil, ErrNotFound
	}
	cp := m
	return &cp, nil
}

var _ Store = (*fakeStore)(nil)

// fakeCart is an in-memory CartReader used by service_test.go/
// handlers_test.go for CreateQuote's cart-empty check and subtotal read,
// without a real Redis-backed cart.Service.
type fakeCart struct {
	mu    sync.Mutex
	carts map[int64]*openapi.Cart
	err   error
}

func newFakeCart() *fakeCart {
	return &fakeCart{carts: map[int64]*openapi.Cart{}}
}

func (f *fakeCart) setCart(customerID int64, c *openapi.Cart) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.carts[customerID] = c
}

func (f *fakeCart) GetCart(_ context.Context, customerID int64) (*openapi.Cart, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	c, ok := f.carts[customerID]
	if !ok {
		return &openapi.Cart{Items: []openapi.CartItem{}, Subtotal: "0.00"}, nil
	}
	return c, nil
}

var _ CartReader = (*fakeCart)(nil)
var errFakeCart = errors.New("fake cart: load failed")
