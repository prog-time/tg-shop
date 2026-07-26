package orders

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
	"time"

	"github.com/prog-time/tg-shop/backend/internal/auth"
	"github.com/prog-time/tg-shop/backend/internal/delivery"
	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// fakeTx is fakeStore's stand-in for a real pgx transaction. fakeStore does
// all of its bookkeeping directly against its own in-memory maps guarded by
// a mutex (like every other package's fakeStore in this codebase), so it has
// no real transactional isolation to model — but it DOES track every stock
// decrement made under it so Rollback can undo them, giving
// TestService_CreateOrder_* rollback-on-failure coverage without a real
// Postgres connection. The actual FOR UPDATE row locking is exercised for
// real only by repo_integration_test.go.
type fakeTx struct {
	store      *fakeStore
	decrements map[int64]int // productID -> qty decremented under this tx
	lockOrder  []int64       // productIDs, in the order LockProductForUpdate was called
	done       bool
	rolledBack bool
}

func (t *fakeTx) Commit(ctx context.Context) error {
	t.done = true
	return nil
}

func (t *fakeTx) Rollback(ctx context.Context) error {
	if t.done {
		return nil
	}
	t.done = true
	t.rolledBack = true
	t.store.mu.Lock()
	defer t.store.mu.Unlock()
	for id, qty := range t.decrements {
		if p, ok := t.store.products[id]; ok {
			p.Stock += qty
		}
	}
	return nil
}

// fakeStore is an in-memory Store used by service_test.go and
// handlers_test.go so business-logic coverage (lock ordering, stock-
// insufficient/empty-cart 409s, attribute-snapshot resolution, rollback-on-
// failure) doesn't require a live database. It mirrors the semantics of
// Repo's actual SQL (see repo.go and repo_integration_test.go, which
// exercises that SQL for real).
type fakeStore struct {
	mu sync.Mutex

	products       map[int64]*ProductLockRecord
	fieldDefs      map[int64][]FieldDefinitionRecord // by category_id
	dictValues     map[int64]DictionaryValueRecord
	paymentMethods map[int64]PaymentMethodRecord

	orders       map[int64]*OrderRecord
	nextOrderID  int64
	nextItemID   int64
	nextOutboxID int64

	outboxEvents []fakeOutboxEvent
	lastTx       *fakeTx // most recently created tx, for assertions
}

type fakeOutboxEvent struct {
	EventType string
	Payload   map[string]any
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		products:       map[int64]*ProductLockRecord{},
		fieldDefs:      map[int64][]FieldDefinitionRecord{},
		dictValues:     map[int64]DictionaryValueRecord{},
		paymentMethods: map[int64]PaymentMethodRecord{},
		orders:         map[int64]*OrderRecord{},
	}
}

func (f *fakeStore) addProduct(p ProductLockRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := p
	f.products[p.ID] = &cp
}

func (f *fakeStore) addFieldDefinition(fd FieldDefinitionRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fieldDefs[fd.CategoryID] = append(f.fieldDefs[fd.CategoryID], fd)
}

func (f *fakeStore) addDictionaryValue(dv DictionaryValueRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dictValues[dv.ID] = dv
}

func (f *fakeStore) addPaymentMethod(pm PaymentMethodRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paymentMethods[pm.ID] = pm
}

func (f *fakeStore) stockOf(id int64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.products[id]; ok {
		return p.Stock
	}
	return -1
}

func (f *fakeStore) Begin(ctx context.Context) (Tx, error) {
	tx := &fakeTx{store: f, decrements: map[int64]int{}}
	f.mu.Lock()
	f.lastTx = tx
	f.mu.Unlock()
	return tx, nil
}

func asFakeTx(tx Tx) *fakeTx {
	ft, ok := tx.(*fakeTx)
	if !ok {
		panic("orders: fakeStore given a Tx it did not create")
	}
	return ft
}

func (f *fakeStore) LockProductForUpdate(ctx context.Context, tx Tx, id int64) (*ProductLockRecord, error) {
	ft := asFakeTx(tx)
	ft.lockOrder = append(ft.lockOrder, id)

	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.products[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *p
	cp.Attributes = cloneAttrs(p.Attributes)
	return &cp, nil
}

func (f *fakeStore) DecrementStock(ctx context.Context, tx Tx, id int64, qty int) error {
	ft := asFakeTx(tx)
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.products[id]
	if !ok {
		return ErrNotFound
	}
	p.Stock -= qty
	ft.decrements[id] += qty
	return nil
}

func (f *fakeStore) ListFieldDefinitionsByCategoryIDs(ctx context.Context, tx Tx, categoryIDs []int64) ([]FieldDefinitionRecord, error) {
	asFakeTx(tx)
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []FieldDefinitionRecord
	seen := map[int64]bool{}
	for _, id := range categoryIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, f.fieldDefs[id]...)
	}
	return out, nil
}

func (f *fakeStore) ListDictionaryValuesByIDs(ctx context.Context, tx Tx, ids []int64) (map[int64]DictionaryValueRecord, error) {
	asFakeTx(tx)
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int64]DictionaryValueRecord{}
	for _, id := range ids {
		if dv, ok := f.dictValues[id]; ok {
			out[id] = dv
		}
	}
	return out, nil
}

func (f *fakeStore) GetActivePaymentMethod(ctx context.Context, tx Tx, id int64) (*PaymentMethodRecord, error) {
	asFakeTx(tx)
	f.mu.Lock()
	defer f.mu.Unlock()
	pm, ok := f.paymentMethods[id]
	if !ok || !pm.IsActive {
		return nil, ErrNotFound
	}
	cp := pm
	return &cp, nil
}

func (f *fakeStore) InsertOrder(ctx context.Context, tx Tx, p InsertOrderParams) (*OrderHeader, error) {
	asFakeTx(tx)
	f.mu.Lock()
	defer f.mu.Unlock()

	f.nextOrderID++
	id := f.nextOrderID
	now := time.Now().UTC().Truncate(time.Second)
	dmID, pmID := p.DeliveryMethodID, p.PaymentMethodID
	f.orders[id] = &OrderRecord{
		ID: id, UserID: p.UserID, DeliveryMethodID: &dmID, PaymentMethodID: &pmID,
		Status: "pending_payment", Total: p.Total,
		DeliveryNameSnapshot: p.DeliveryNameSnapshot, DeliveryPriceSnapshot: p.DeliveryPriceSnapshot,
		PaymentNameSnapshot: p.PaymentNameSnapshot, Address: p.Address,
		CreatedAt: now, UpdatedAt: now,
	}
	return &OrderHeader{ID: id, CreatedAt: now, UpdatedAt: now}, nil
}

func (f *fakeStore) InsertOrderItem(ctx context.Context, tx Tx, orderID int64, item InsertOrderItemParams) (int64, error) {
	asFakeTx(tx)
	f.mu.Lock()
	defer f.mu.Unlock()

	rec, ok := f.orders[orderID]
	if !ok {
		return 0, ErrNotFound
	}
	f.nextItemID++
	id := f.nextItemID
	pid := item.ProductID
	attrs := item.Attributes
	if attrs == nil {
		attrs = []openapi.AttributeSnapshot{}
	}
	rec.Items = append(rec.Items, OrderItemRecord{
		ID: id, ProductID: &pid, Name: item.Name, Price: item.Price, Quantity: item.Quantity, Attributes: attrs,
	})
	return id, nil
}

func (f *fakeStore) InsertOutboxEvent(ctx context.Context, tx Tx, eventType string, payload map[string]any) (int64, error) {
	asFakeTx(tx)
	f.mu.Lock()
	defer f.mu.Unlock()

	f.nextOutboxID++
	id := f.nextOutboxID
	stamped := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		stamped[k] = v
	}
	stamped["outbox_id"] = id
	f.outboxEvents = append(f.outboxEvents, fakeOutboxEvent{EventType: eventType, Payload: stamped})
	return id, nil
}

func (f *fakeStore) GetOrderByID(ctx context.Context, id int64) (*OrderRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.orders[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *rec
	cp.Items = append([]OrderItemRecord{}, rec.Items...)
	return &cp, nil
}

func (f *fakeStore) ListOrdersByCustomer(ctx context.Context, customerID int64, flt Filter) ([]OrderRecord, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var matched []OrderRecord
	for _, rec := range f.orders {
		if rec.UserID != customerID {
			continue
		}
		if len(flt.Status) > 0 {
			ok := false
			for _, st := range flt.Status {
				if st == rec.Status {
					ok = true
					break
				}
			}
			if !ok {
				continue
			}
		}
		if flt.CreatedAtGTE != nil && rec.CreatedAt.Before(*flt.CreatedAtGTE) {
			continue
		}
		if flt.CreatedAtLTE != nil && rec.CreatedAt.After(*flt.CreatedAtLTE) {
			continue
		}
		cp := *rec
		cp.Items = append([]OrderItemRecord{}, rec.Items...)
		matched = append(matched, cp)
	}

	sort.SliceStable(matched, func(i, j int) bool {
		if flt.SortField == "total" {
			ci, _ := moneyToCents(matched[i].Total)
			cj, _ := moneyToCents(matched[j].Total)
			if flt.SortDesc {
				return ci > cj
			}
			return ci < cj
		}
		if flt.SortDesc {
			return matched[i].CreatedAt.After(matched[j].CreatedAt)
		}
		return matched[i].CreatedAt.Before(matched[j].CreatedAt)
	})

	total := len(matched)
	start := httpx.Offset(flt.Page, flt.Limit)
	if start > total {
		start = total
	}
	end := start + flt.Limit
	if end > total {
		end = total
	}
	return matched[start:end], total, nil
}

var _ Store = (*fakeStore)(nil)

func cloneAttrs(in map[string]json.RawMessage) map[string]json.RawMessage {
	if in == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// fakeCart is an in-memory CartStore used by service_test.go/handlers_test.go.
type fakeCart struct {
	mu      sync.Mutex
	items   map[int64]map[int64]int // telegramID -> productID -> qty
	cleared []int64
}

func newFakeCart() *fakeCart {
	return &fakeCart{items: map[int64]map[int64]int{}}
}

func (f *fakeCart) setItems(telegramID int64, items map[int64]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[telegramID] = items
}

func (f *fakeCart) RawItems(ctx context.Context, customerID int64) (map[int64]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int64]int{}
	for k, v := range f.items[customerID] {
		out[k] = v
	}
	return out, nil
}

func (f *fakeCart) ClearCart(ctx context.Context, customerID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared = append(f.cleared, customerID)
	delete(f.items, customerID)
	return nil
}

var _ CartStore = (*fakeCart)(nil)

// fakeCustomers is an in-memory CustomerStore used by service_test.go/
// handlers_test.go, mirroring auth's own fakeStore's
// UpsertCustomerByTelegramID semantics closely enough for these tests.
type fakeCustomers struct {
	mu           sync.Mutex
	byTelegramID map[int64]*auth.CustomerRecord
	nextID       int64
}

func newFakeCustomers() *fakeCustomers {
	return &fakeCustomers{byTelegramID: map[int64]*auth.CustomerRecord{}}
}

func (f *fakeCustomers) UpsertCustomerByTelegramID(ctx context.Context, u auth.TelegramUser) (*auth.CustomerRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.byTelegramID[u.ID]; ok {
		cp := *c
		return &cp, nil
	}
	f.nextID++
	c := &auth.CustomerRecord{ID: f.nextID, TelegramID: u.ID}
	f.byTelegramID[u.ID] = c
	cp := *c
	return &cp, nil
}

var _ CustomerStore = (*fakeCustomers)(nil)

// fakeDelivery is an in-memory DeliveryQuoter used by service_test.go/
// handlers_test.go, standing in for *delivery.Service so checkout tests
// don't need a real delivery.Store.
type fakeDelivery struct {
	mu      sync.Mutex
	methods map[int64]delivery.Quote
	err     error
}

func newFakeDelivery() *fakeDelivery {
	return &fakeDelivery{methods: map[int64]delivery.Quote{}}
}

func (f *fakeDelivery) add(q delivery.Quote) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.methods[q.DeliveryMethodID] = q
}

func (f *fakeDelivery) Quote(ctx context.Context, deliveryMethodID int64, cartSubtotal string) (*delivery.Quote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	q, ok := f.methods[deliveryMethodID]
	if !ok {
		return nil, delivery.ErrNotFound
	}
	cp := q
	return &cp, nil
}

var _ DeliveryQuoter = (*fakeDelivery)(nil)
