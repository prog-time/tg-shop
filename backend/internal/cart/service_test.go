package cart

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newTestRedis(t *testing.T) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	return redis.NewClient(&redis.Options{Addr: mr.Addr()}), mr
}

func newTestService(t *testing.T, products *fakeProductStore) (*Service, *miniredis.Miniredis) {
	t.Helper()
	rdb, mr := newTestRedis(t)
	return &Service{Redis: rdb, Products: products, TTL: time.Hour}, mr
}

func TestService_GetCart_EmptyCartIsValidNotAnError(t *testing.T) {
	svc, _ := newTestService(t, newFakeProductStore())

	cart, err := svc.GetCart(context.Background(), 42)
	if err != nil {
		t.Fatalf("GetCart: %v", err)
	}
	if len(cart.Items) != 0 || cart.ItemCount != 0 || cart.Subtotal != "0.00" {
		t.Fatalf("expected an empty cart, got %+v", cart)
	}
}

func TestService_AddItem_AdditiveNotReplacing(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 2); err != nil {
		t.Fatalf("AddItem (1st): %v", err)
	}
	cart, err := svc.AddItem(context.Background(), 42, 1, 3)
	if err != nil {
		t.Fatalf("AddItem (2nd): %v", err)
	}
	if len(cart.Items) != 1 || cart.Items[0].Quantity != 5 {
		t.Fatalf("expected quantity to accumulate to 5, got %+v", cart.Items)
	}
	if cart.Subtotal != "50.00" || cart.ItemCount != 5 {
		t.Fatalf("unexpected cart totals: subtotal=%s item_count=%d", cart.Subtotal, cart.ItemCount)
	}
}

func TestService_AddItem_RejectsQuantityBelowOne(t *testing.T) {
	svc, _ := newTestService(t, newFakeProductStore())

	_, err := svc.AddItem(context.Background(), 42, 1, 0)
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "quantity" {
		t.Fatalf("err = %v, want a *ValidationError on field=quantity", err)
	}
}

func TestService_AddItem_UnknownProductReturns404Sentinel(t *testing.T) {
	svc, _ := newTestService(t, newFakeProductStore())

	_, err := svc.AddItem(context.Background(), 42, 999, 1)
	if !errors.Is(err, ErrProductNotFound) {
		t.Fatalf("err = %v, want ErrProductNotFound", err)
	}
}

func TestService_AddItem_InactiveProductReturns404Sentinel(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 5, IsActive: false}
	svc, _ := newTestService(t, products)

	_, err := svc.AddItem(context.Background(), 42, 1, 1)
	if !errors.Is(err, ErrProductNotFound) {
		t.Fatalf("err = %v, want ErrProductNotFound", err)
	}
}

func TestService_AddItem_ExceedsStockReturns409Sentinel(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 3, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 2); err != nil {
		t.Fatalf("AddItem (within stock): %v", err)
	}
	if _, err := svc.AddItem(context.Background(), 42, 1, 2); !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("err = %v, want ErrInsufficientStock (2+2 > stock 3)", err)
	}
}

func TestService_UpdateItem_SetsAbsoluteQuantity(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 5); err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	cart, err := svc.UpdateItem(context.Background(), 42, 1, 2)
	if err != nil {
		t.Fatalf("UpdateItem: %v", err)
	}
	if len(cart.Items) != 1 || cart.Items[0].Quantity != 2 {
		t.Fatalf("expected quantity to be set to exactly 2 (not additive), got %+v", cart.Items)
	}
}

func TestService_UpdateItem_LineNotInCartReturns404Sentinel(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, _ := newTestService(t, products)

	_, err := svc.UpdateItem(context.Background(), 42, 1, 2)
	if !errors.Is(err, ErrLineNotFound) {
		t.Fatalf("err = %v, want ErrLineNotFound", err)
	}
}

func TestService_UpdateItem_RejectsZeroQuantity(t *testing.T) {
	svc, _ := newTestService(t, newFakeProductStore())

	_, err := svc.UpdateItem(context.Background(), 42, 1, 0)
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "quantity" {
		t.Fatalf("err = %v, want a *ValidationError on field=quantity", err)
	}
}

func TestService_UpdateItem_ExceedsStockReturns409Sentinel(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 3, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 1); err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	if _, err := svc.UpdateItem(context.Background(), 42, 1, 10); !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("err = %v, want ErrInsufficientStock", err)
	}
}

func TestService_RemoveItem_Success(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 1); err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	cart, err := svc.RemoveItem(context.Background(), 42, 1)
	if err != nil {
		t.Fatalf("RemoveItem: %v", err)
	}
	if len(cart.Items) != 0 {
		t.Fatalf("expected the cart to be empty after removing its only line, got %+v", cart.Items)
	}
}

func TestService_RemoveItem_WorksEvenWhenProductNoLongerExists(t *testing.T) {
	// RemoveItem must never consult the catalog — a customer must always be
	// able to delete a stale line, even for a product that has since been
	// deleted entirely from `products`.
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 1); err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	delete(products.products, 1) // simulate the product vanishing from the catalog

	cart, err := svc.RemoveItem(context.Background(), 42, 1)
	if err != nil {
		t.Fatalf("RemoveItem after product deletion: %v", err)
	}
	if len(cart.Items) != 0 {
		t.Fatalf("expected the line to be removed regardless, got %+v", cart.Items)
	}
}

func TestService_RemoveItem_LineNotInCartReturns404Sentinel(t *testing.T) {
	svc, _ := newTestService(t, newFakeProductStore())

	_, err := svc.RemoveItem(context.Background(), 42, 1)
	if !errors.Is(err, ErrLineNotFound) {
		t.Fatalf("err = %v, want ErrLineNotFound", err)
	}
}

func TestService_GetCart_ExcludesInactiveProductLineButKeepsItStored(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 2); err != nil {
		t.Fatalf("AddItem: %v", err)
	}

	// Deactivate the product in the catalog (simulating an admin write, out
	// of scope here) without touching the cart.
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: false}

	cart, err := svc.GetCart(context.Background(), 42)
	if err != nil {
		t.Fatalf("GetCart: %v", err)
	}
	if len(cart.Items) != 0 || cart.ItemCount != 0 {
		t.Fatalf("expected the inactive product's line to be excluded from the response, got %+v", cart.Items)
	}

	// Reactivating the product must bring the line back — it was never
	// deleted from Redis, only hidden from the response.
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	cart, err = svc.GetCart(context.Background(), 42)
	if err != nil {
		t.Fatalf("GetCart (reactivated): %v", err)
	}
	if len(cart.Items) != 1 || cart.Items[0].Quantity != 2 {
		t.Fatalf("expected the line to reappear once the product is active again, got %+v", cart.Items)
	}
}

func TestService_ClearCart_EmptiesTheCart(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 2); err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	if err := svc.ClearCart(context.Background(), 42); err != nil {
		t.Fatalf("ClearCart: %v", err)
	}
	cart, err := svc.GetCart(context.Background(), 42)
	if err != nil {
		t.Fatalf("GetCart: %v", err)
	}
	if len(cart.Items) != 0 {
		t.Fatalf("expected an empty cart after ClearCart, got %+v", cart.Items)
	}
}

func TestService_Mutation_RefreshesTTL_ReadDoesNot(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, mr := newTestService(t, products)
	svc.TTL = time.Hour

	if _, err := svc.AddItem(context.Background(), 42, 1, 1); err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	key := cartKey(42)
	ttlAfterMutation := mr.TTL(key)
	if ttlAfterMutation <= 0 {
		t.Fatalf("expected a positive TTL after a mutation, got %v", ttlAfterMutation)
	}

	// Fast-forward most of the TTL, then perform a bare read: it must NOT
	// refresh the expiry (see DefaultTTL's doc comment — only mutations do).
	mr.FastForward(50 * time.Minute)
	if _, err := svc.GetCart(context.Background(), 42); err != nil {
		t.Fatalf("GetCart: %v", err)
	}
	ttlAfterRead := mr.TTL(key)
	if ttlAfterRead <= 0 {
		t.Fatalf("cart should not have expired yet, got ttl=%v", ttlAfterRead)
	}
	if ttlAfterRead >= ttlAfterMutation {
		t.Fatalf("a bare GET must not refresh the TTL: before=%v after=%v", ttlAfterMutation, ttlAfterRead)
	}
}

func TestService_RawItems_ReturnsPlainQuantitiesNoRepricing(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	svc, _ := newTestService(t, products)

	if _, err := svc.AddItem(context.Background(), 42, 1, 3); err != nil {
		t.Fatalf("AddItem: %v", err)
	}

	// Deactivate the product after adding it: RawItems must still return the
	// raw line (unlike buildWire, which would silently exclude it) — checkout
	// is responsible for its own stock/active validation against the locked
	// row, not this read.
	snap := products.products[1]
	snap.IsActive = false
	products.products[1] = snap

	items, err := svc.RawItems(context.Background(), 42)
	if err != nil {
		t.Fatalf("RawItems: %v", err)
	}
	if len(items) != 1 || items[1] != 3 {
		t.Fatalf("expected {1: 3}, got %+v", items)
	}
}

func TestService_RawItems_EmptyCartReturnsEmptyMap(t *testing.T) {
	svc, _ := newTestService(t, newFakeProductStore())

	items, err := svc.RawItems(context.Background(), 42)
	if err != nil {
		t.Fatalf("RawItems: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected an empty map, got %+v", items)
	}
}
