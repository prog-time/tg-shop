package orders

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/prog-time/tg-shop/backend/internal/auth"
	"github.com/prog-time/tg-shop/backend/internal/delivery"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

func testAddress() openapi.Address {
	return openapi.Address{Country: "RU", City: "Moscow", Street: "Tverskaya", Building: "1"}
}

type testDeps struct {
	store     *fakeStore
	cart      *fakeCart
	customers *fakeCustomers
	deliv     *fakeDelivery
	svc       *Service
}

func newTestDeps() *testDeps {
	d := &testDeps{
		store:     newFakeStore(),
		cart:      newFakeCart(),
		customers: newFakeCustomers(),
		deliv:     newFakeDelivery(),
	}
	d.svc = &Service{Repo: d.store, Cart: d.cart, Customers: d.customers, Delivery: d.deliv}
	return d
}

func baseCreateOrderRequest() openapi.CreateOrderRequest {
	return openapi.CreateOrderRequest{
		DeliveryMethodId: 1,
		PaymentMethodId:  1,
		Address:          testAddress(),
	}
}

func TestService_CreateOrder_HappyPath(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 5, IsActive: true})
	d.store.addProduct(ProductLockRecord{ID: 2, CategoryID: 10, Name: "Sock", Price: "5.00", Stock: 5, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "100.00"})
	d.cart.setItems(42, map[int64]int{1: 2, 2: 1}) // 2*10.00 + 1*5.00 = 25.00

	tgUser := auth.TelegramUser{ID: 42, FirstName: "Neo"}
	order, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest())
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}

	if order.Subtotal != "25.00" {
		t.Fatalf("subtotal = %s, want 25.00", order.Subtotal)
	}
	if order.DeliveryPrice != "100.00" || order.DeliveryName != "Standard" {
		t.Fatalf("unexpected delivery snapshot: %+v", order)
	}
	if order.Total != "125.00" {
		t.Fatalf("total = %s, want 125.00", order.Total)
	}
	if order.Status != openapi.OrderStatus("pending_payment") {
		t.Fatalf("status = %s, want pending_payment", order.Status)
	}
	if order.Number != OrderNumber(order.Id) {
		t.Fatalf("number = %s, want %s", order.Number, OrderNumber(order.Id))
	}
	if order.PaymentMethodName != "YooKassa" {
		t.Fatalf("payment_method_name = %s, want YooKassa", order.PaymentMethodName)
	}
	if len(order.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(order.Items))
	}

	// Stock decremented for real.
	if got := d.store.stockOf(1); got != 3 {
		t.Fatalf("product 1 stock = %d, want 3", got)
	}
	if got := d.store.stockOf(2); got != 4 {
		t.Fatalf("product 2 stock = %d, want 4", got)
	}

	// Cart cleared only after commit.
	if len(d.cart.cleared) != 1 || d.cart.cleared[0] != 42 {
		t.Fatalf("expected cart to be cleared for customer 42, got %+v", d.cart.cleared)
	}
	if items, _ := d.cart.RawItems(context.Background(), 42); len(items) != 0 {
		t.Fatalf("expected cart to be empty after checkout, got %+v", items)
	}

	// Exactly one outbox event, with the fixed contract shape.
	if len(d.store.outboxEvents) != 1 {
		t.Fatalf("expected exactly 1 outbox event, got %d", len(d.store.outboxEvents))
	}
	ev := d.store.outboxEvents[0]
	if ev.EventType != "order.created" {
		t.Fatalf("event_type = %s, want order.created", ev.EventType)
	}
	wantKeys := []string{"outbox_id", "order_id", "order_number", "telegram_id", "total", "delivery_name", "created_at"}
	if len(ev.Payload) != len(wantKeys) {
		t.Fatalf("payload has %d keys, want %d: %+v", len(ev.Payload), len(wantKeys), ev.Payload)
	}
	for _, k := range wantKeys {
		if _, ok := ev.Payload[k]; !ok {
			t.Fatalf("payload missing key %q: %+v", k, ev.Payload)
		}
	}
	if ev.Payload["order_id"] != order.Id {
		t.Fatalf("payload order_id = %v, want %v", ev.Payload["order_id"], order.Id)
	}
	if ev.Payload["order_number"] != order.Number {
		t.Fatalf("payload order_number = %v, want %v", ev.Payload["order_number"], order.Number)
	}
	if ev.Payload["telegram_id"] != int64(42) {
		t.Fatalf("payload telegram_id = %v, want 42", ev.Payload["telegram_id"])
	}
	if ev.Payload["total"] != "125.00" {
		t.Fatalf("payload total = %v, want 125.00", ev.Payload["total"])
	}
	if ev.Payload["delivery_name"] != "Standard" {
		t.Fatalf("payload delivery_name = %v, want Standard", ev.Payload["delivery_name"])
	}
	// outbox_id stamped onto its own row (see InsertOutboxEvent's contract).
	if ev.Payload["outbox_id"] != int64(1) {
		t.Fatalf("payload outbox_id = %v, want 1", ev.Payload["outbox_id"])
	}
}

func TestService_CreateOrder_EmptyCartReturnsErrCartEmpty(t *testing.T) {
	d := newTestDeps()
	tgUser := auth.TelegramUser{ID: 42}
	if _, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest()); !errors.Is(err, ErrCartEmpty) {
		t.Fatalf("err = %v, want ErrCartEmpty", err)
	}
}

func TestService_CreateOrder_InsufficientStockRollsBack(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 1, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "100.00"})
	d.cart.setItems(42, map[int64]int{1: 5}) // only 1 in stock

	tgUser := auth.TelegramUser{ID: 42}
	_, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest())
	if !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("err = %v, want ErrInsufficientStock", err)
	}

	// Nothing committed: stock untouched, no order written, cart not cleared.
	if got := d.store.stockOf(1); got != 1 {
		t.Fatalf("stock after failed checkout = %d, want 1 (unchanged)", got)
	}
	if len(d.store.orders) != 0 {
		t.Fatalf("expected no order to be written, got %d", len(d.store.orders))
	}
	if len(d.cart.cleared) != 0 {
		t.Fatalf("expected cart NOT to be cleared on a failed checkout, got %+v", d.cart.cleared)
	}
	if d.store.lastTx == nil || !d.store.lastTx.rolledBack {
		t.Fatal("expected the checkout transaction to have been rolled back")
	}
}

func TestService_CreateOrder_InactiveProductReturnsErrInsufficientStock(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: false})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "100.00"})
	d.cart.setItems(42, map[int64]int{1: 1})

	tgUser := auth.TelegramUser{ID: 42}
	_, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest())
	if !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("err = %v, want ErrInsufficientStock", err)
	}
}

func TestService_CreateOrder_DeletedProductReturnsErrInsufficientStock(t *testing.T) {
	d := newTestDeps()
	// Product 1 was in the cart but no longer exists at all.
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "100.00"})
	d.cart.setItems(42, map[int64]int{1: 1})

	tgUser := auth.TelegramUser{ID: 42}
	_, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest())
	if !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("err = %v, want ErrInsufficientStock", err)
	}
}

func TestService_CreateOrder_UnknownDeliveryMethodPropagatesDeliveryErrNotFound(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.cart.setItems(42, map[int64]int{1: 1})
	// No quote registered for delivery method 1 -> fakeDelivery returns ErrNotFound.

	tgUser := auth.TelegramUser{ID: 42}
	_, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest())
	if !errors.Is(err, delivery.ErrNotFound) {
		t.Fatalf("err = %v, want delivery.ErrNotFound", err)
	}
	// Rolled back: stock must not have been decremented.
	if got := d.store.stockOf(1); got != 10 {
		t.Fatalf("stock = %d, want 10 (unchanged)", got)
	}
}

func TestService_CreateOrder_UnknownPaymentMethodReturnsErrNotFound(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "100.00"})
	d.cart.setItems(42, map[int64]int{1: 1})
	// No payment method 1 registered.

	tgUser := auth.TelegramUser{ID: 42}
	_, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestService_CreateOrder_InactivePaymentMethodReturnsErrNotFound(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "Retired", IsActive: false})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "100.00"})
	d.cart.setItems(42, map[int64]int{1: 1})

	tgUser := auth.TelegramUser{ID: 42}
	_, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestService_CreateOrder_ValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		req  openapi.CreateOrderRequest
	}{
		{"zero delivery_method_id", openapi.CreateOrderRequest{DeliveryMethodId: 0, PaymentMethodId: 1, Address: testAddress()}},
		{"zero payment_method_id", openapi.CreateOrderRequest{DeliveryMethodId: 1, PaymentMethodId: 0, Address: testAddress()}},
		{"missing address.city", openapi.CreateOrderRequest{DeliveryMethodId: 1, PaymentMethodId: 1, Address: openapi.Address{Country: "RU", Street: "Tverskaya", Building: "1"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newTestDeps()
			d.cart.setItems(42, map[int64]int{1: 1})
			tgUser := auth.TelegramUser{ID: 42}
			_, err := d.svc.CreateOrder(context.Background(), tgUser, tt.req)
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("err = %v (%T), want *ValidationError", err, err)
			}
		})
	}
}

func TestService_CreateOrder_LockOrderingIsAscendingRegardlessOfMapIteration(t *testing.T) {
	d := newTestDeps()
	for _, id := range []int64{5, 1, 3, 2, 4} {
		d.store.addProduct(ProductLockRecord{ID: id, CategoryID: 10, Name: "P", Price: "1.00", Stock: 10, IsActive: true})
	}
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "0.00"})
	d.cart.setItems(42, map[int64]int{5: 1, 1: 1, 3: 1, 2: 1, 4: 1})

	tgUser := auth.TelegramUser{ID: 42}
	if _, err := d.svc.CreateOrder(context.Background(), tgUser, baseCreateOrderRequest()); err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}

	got := d.store.lastTx.lockOrder
	want := []int64{1, 2, 3, 4, 5}
	if len(got) != len(want) {
		t.Fatalf("lock order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("lock order = %v, want ascending %v", got, want)
		}
	}
}

func TestService_GetMyOrder_IDORReturnsErrForbidden(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "0.00"})
	d.cart.setItems(42, map[int64]int{1: 1})

	owner := auth.TelegramUser{ID: 42}
	order, err := d.svc.CreateOrder(context.Background(), owner, baseCreateOrderRequest())
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}

	stranger := auth.TelegramUser{ID: 999}
	_, err = d.svc.GetMyOrder(context.Background(), stranger, order.Id)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden", err)
	}

	// The owner themselves can still fetch it.
	got, err := d.svc.GetMyOrder(context.Background(), owner, order.Id)
	if err != nil {
		t.Fatalf("GetMyOrder (owner): %v", err)
	}
	if got.Id != order.Id {
		t.Fatalf("got order %d, want %d", got.Id, order.Id)
	}
}

func TestService_GetMyOrder_UnknownOrderReturnsErrNotFound(t *testing.T) {
	d := newTestDeps()
	tgUser := auth.TelegramUser{ID: 42}
	if _, err := d.svc.GetMyOrder(context.Background(), tgUser, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestService_ListMyOrders_ScopedToCustomer(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "0.00"})

	d.cart.setItems(42, map[int64]int{1: 1})
	if _, err := d.svc.CreateOrder(context.Background(), auth.TelegramUser{ID: 42}, baseCreateOrderRequest()); err != nil {
		t.Fatalf("CreateOrder (42): %v", err)
	}
	d.cart.setItems(43, map[int64]int{1: 1})
	if _, err := d.svc.CreateOrder(context.Background(), auth.TelegramUser{ID: 43}, baseCreateOrderRequest()); err != nil {
		t.Fatalf("CreateOrder (43): %v", err)
	}

	result, err := d.svc.ListMyOrders(context.Background(), auth.TelegramUser{ID: 42}, openapi.ListMyOrdersParams{})
	if err != nil {
		t.Fatalf("ListMyOrders: %v", err)
	}
	if result.Meta.Total != 1 || len(result.Items) != 1 {
		t.Fatalf("expected exactly 1 order scoped to customer 42, got %+v", result)
	}
}

// --- attribute snapshot resolution -----------------------------------------

func TestBuildAttributeSnapshots_ResolvesDictionaryToText(t *testing.T) {
	fieldDefs := []FieldDefinitionRecord{
		{ID: 1, CategoryID: 10, Code: "color", Label: "Color", Type: string(openapi.FieldDefinitionTypeDictionary)},
	}
	dictByID := map[int64]DictionaryValueRecord{100: {ID: 100, Value: "Red"}}
	attrs := map[string]json.RawMessage{"1": json.RawMessage(`[100]`)}

	got, err := buildAttributeSnapshots(attrs, fieldDefs, dictByID)
	if err != nil {
		t.Fatalf("buildAttributeSnapshots: %v", err)
	}
	if len(got) != 1 || got[0].Code != "color" || got[0].Label != "Color" {
		t.Fatalf("unexpected snapshots: %+v", got)
	}
	val, err := got[0].Value.AsAttributeSnapshotValue0()
	if err != nil {
		t.Fatalf("AsAttributeSnapshotValue0: %v", err)
	}
	if val != "Red" {
		t.Fatalf("value = %q, want %q (plain text, not the dictionary_value_id)", val, "Red")
	}
}

func TestBuildAttributeSnapshots_ResolvesDictionaryMultiToArray(t *testing.T) {
	fieldDefs := []FieldDefinitionRecord{
		{ID: 1, CategoryID: 10, Code: "materials", Label: "Materials", Type: string(openapi.FieldDefinitionTypeDictionaryMulti)},
	}
	dictByID := map[int64]DictionaryValueRecord{100: {ID: 100, Value: "Leather"}, 200: {ID: 200, Value: "Cotton"}}
	attrs := map[string]json.RawMessage{"1": json.RawMessage(`[100, 200]`)}

	got, err := buildAttributeSnapshots(attrs, fieldDefs, dictByID)
	if err != nil {
		t.Fatalf("buildAttributeSnapshots: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 snapshot, got %d", len(got))
	}
	val, err := got[0].Value.AsAttributeSnapshotValue1()
	if err != nil {
		t.Fatalf("AsAttributeSnapshotValue1: %v", err)
	}
	if len(val) != 2 || val[0] != "Leather" || val[1] != "Cotton" {
		t.Fatalf("value = %+v, want [Leather Cotton]", val)
	}
}

func TestBuildAttributeSnapshots_ScalarTypesEncodeAsText(t *testing.T) {
	fieldDefs := []FieldDefinitionRecord{
		{ID: 1, CategoryID: 10, Code: "size", Label: "Size", Type: string(openapi.FieldDefinitionTypeNumber)},
		{ID: 2, CategoryID: 10, Code: "waterproof", Label: "Waterproof", Type: string(openapi.FieldDefinitionTypeBool)},
		{ID: 3, CategoryID: 10, Code: "note", Label: "Note", Type: "string"},
	}
	attrs := map[string]json.RawMessage{
		"1": json.RawMessage(`42.5`),
		"2": json.RawMessage(`true`),
		"3": json.RawMessage(`"hand wash only"`),
	}

	got, err := buildAttributeSnapshots(attrs, fieldDefs, nil)
	if err != nil {
		t.Fatalf("buildAttributeSnapshots: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 snapshots, got %d", len(got))
	}
	byCode := map[string]openapi.AttributeSnapshot{}
	for _, s := range got {
		byCode[s.Code] = s
	}
	sizeVal, _ := byCode["size"].Value.AsAttributeSnapshotValue0()
	if sizeVal != "42.5" {
		t.Fatalf("size value = %q, want 42.5", sizeVal)
	}
	waterproofVal, _ := byCode["waterproof"].Value.AsAttributeSnapshotValue0()
	if waterproofVal != "true" {
		t.Fatalf("waterproof value = %q, want true", waterproofVal)
	}
	noteVal, _ := byCode["note"].Value.AsAttributeSnapshotValue0()
	if noteVal != "hand wash only" {
		t.Fatalf("note value = %q, want %q", noteVal, "hand wash only")
	}
}

func TestBuildAttributeSnapshots_MissingDictionaryValueIsSkipped(t *testing.T) {
	fieldDefs := []FieldDefinitionRecord{
		{ID: 1, CategoryID: 10, Code: "color", Label: "Color", Type: string(openapi.FieldDefinitionTypeDictionary)},
	}
	attrs := map[string]json.RawMessage{"1": json.RawMessage(`[999]`)} // 999 not in dictByID

	got, err := buildAttributeSnapshots(attrs, fieldDefs, map[int64]DictionaryValueRecord{})
	if err != nil {
		t.Fatalf("buildAttributeSnapshots: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected the attribute to be skipped entirely, got %+v", got)
	}
}
