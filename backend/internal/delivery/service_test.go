package delivery

import (
	"context"
	"errors"
	"testing"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

func testAddress() openapi.Address {
	return openapi.Address{Country: "RU", City: "Moscow", Street: "Tverskaya", Building: "1"}
}

func TestService_Quote_ReturnsBasePriceBelowThreshold(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "standard", Name: "Standard", Price: "300.00", IsActive: true,
		Config: []byte(`{"free_from": "3000.00"}`)})
	svc := &Service{Repo: store}

	q, err := svc.Quote(context.Background(), 1, "1000.00")
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if q.Cost != "300.00" || q.Name != "Standard" || q.DeliveryMethodID != 1 {
		t.Fatalf("unexpected quote: %+v", q)
	}
}

func TestService_Quote_FreeOverThreshold(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "standard", Name: "Standard", Price: "300.00", IsActive: true,
		Config: []byte(`{"free_from": "3000.00"}`)})
	svc := &Service{Repo: store}

	q, err := svc.Quote(context.Background(), 1, "3000.00")
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if q.Cost != "0.00" {
		t.Fatalf("expected free delivery at/above threshold, got cost=%s", q.Cost)
	}

	// Comfortably above the threshold too, not just exactly at it.
	q2, err := svc.Quote(context.Background(), 1, "5000.00")
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if q2.Cost != "0.00" {
		t.Fatalf("expected free delivery above threshold, got cost=%s", q2.Cost)
	}
}

func TestService_Quote_NoConfigChargesBasePrice(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "express", Name: "Express", Price: "500.00", IsActive: true})
	svc := &Service{Repo: store}

	q, err := svc.Quote(context.Background(), 1, "999999.00")
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if q.Cost != "500.00" {
		t.Fatalf("expected base price with no config, got cost=%s", q.Cost)
	}
}

func TestService_Quote_UnknownMethodReturnsErrNotFound(t *testing.T) {
	svc := &Service{Repo: newFakeStore()}
	if _, err := svc.Quote(context.Background(), 404, "0.00"); err != ErrNotFound {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestService_Quote_InactiveMethodReturnsErrNotFound(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "retired", Name: "Retired", Price: "100.00", IsActive: false})
	svc := &Service{Repo: store}

	if _, err := svc.Quote(context.Background(), 1, "0.00"); err != ErrNotFound {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestService_CreateQuote_EmptyCartReturnsErrCartEmpty(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "standard", Name: "Standard", Price: "300.00", IsActive: true})
	svc := &Service{Repo: store, Cart: newFakeCart()}

	req := openapi.DeliveryQuoteRequest{DeliveryMethodId: 1, Address: testAddress()}
	if _, err := svc.CreateQuote(context.Background(), 1, req); err != ErrCartEmpty {
		t.Fatalf("err = %v, want ErrCartEmpty", err)
	}
}

func TestService_CreateQuote_Success(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "standard", Name: "Standard", Price: "300.00", IsActive: true,
		Config: []byte(`{"free_from": "1000.00"}`)})
	cart := newFakeCart()
	cart.setCart(42, &openapi.Cart{
		Items:    []openapi.CartItem{{ProductId: 1, Name: "Shoe", Price: "1500.00", Quantity: 1, LineTotal: "1500.00"}},
		Subtotal: "1500.00",
	})
	svc := &Service{Repo: store, Cart: cart}

	req := openapi.DeliveryQuoteRequest{DeliveryMethodId: 1, Address: testAddress()}
	q, err := svc.CreateQuote(context.Background(), 42, req)
	if err != nil {
		t.Fatalf("CreateQuote: %v", err)
	}
	if q.Cost != "0.00" || q.DeliveryMethodId != 1 {
		t.Fatalf("unexpected quote: %+v", q)
	}
}

func TestService_CreateQuote_ValidationErrors(t *testing.T) {
	svc := &Service{Repo: newFakeStore(), Cart: newFakeCart()}

	tests := []struct {
		name string
		req  openapi.DeliveryQuoteRequest
	}{
		{"zero delivery_method_id", openapi.DeliveryQuoteRequest{DeliveryMethodId: 0, Address: testAddress()}},
		{"missing country", openapi.DeliveryQuoteRequest{DeliveryMethodId: 1, Address: openapi.Address{City: "Moscow", Street: "Tverskaya", Building: "1"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.CreateQuote(context.Background(), 1, tt.req)
			var ve *ValidationError
			if err == nil {
				t.Fatal("expected a ValidationError")
			}
			if !errors.As(err, &ve) {
				t.Fatalf("err = %v (%T), want *ValidationError", err, err)
			}
		})
	}
}
