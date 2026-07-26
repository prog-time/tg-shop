package delivery

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// buildSignedInitData independently replicates Telegram's documented
// initData signing algorithm, the same way every other package's
// handlers_test.go does (duplicated per-package rather than shared).
func buildSignedInitData(t *testing.T, botToken string, telegramID int64) string {
	t.Helper()
	fields := map[string]string{
		"auth_date": strconv.FormatInt(time.Now().Unix(), 10),
		"user":      `{"id":` + strconv.FormatInt(telegramID, 10) + `,"first_name":"Test"}`,
	}

	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+fields[k])
	}
	dataCheckString := strings.Join(pairs, "\n")

	secretKey := hmac.New(sha256.New, []byte("WebAppData"))
	secretKey.Write([]byte(botToken))
	mac := hmac.New(sha256.New, secretKey.Sum(nil))
	mac.Write([]byte(dataCheckString))
	hash := hex.EncodeToString(mac.Sum(nil))

	values := url.Values{}
	for k, v := range fields {
		values.Set(k, v)
	}
	values.Set("hash", hash)
	return values.Encode()
}

const testBotToken = "test-bot-token"

func decodeDataEnvelope(t *testing.T, body []byte, v any) {
	t.Helper()
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("invalid envelope JSON: %v, raw: %s", err, body)
	}
	if err := json.Unmarshal(envelope.Data, v); err != nil {
		t.Fatalf("invalid data payload: %v, raw: %s", err, envelope.Data)
	}
}

func newTestRouter(store *fakeStore, cart *fakeCart) chi.Router {
	svc := &Service{Repo: store, Cart: cart}
	h := &Handlers{Service: svc}
	r := chi.NewRouter()
	h.Mount(r, testBotToken)
	return r
}

func TestHandlers_ListDeliveryMethods_RequiresInitData(t *testing.T) {
	r := newTestRouter(newFakeStore(), newFakeCart())

	req := httptest.NewRequest(http.MethodGet, "/delivery-methods", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnauthorized, rec.Body.String())
	}
}

func TestHandlers_ListDeliveryMethods_OnlyActive(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "standard", Name: "Standard", Price: "300.00", IsActive: true})
	store.add(MethodRecord{ID: 2, Code: "retired", Name: "Retired", Price: "100.00", IsActive: false})
	r := newTestRouter(store, newFakeCart())

	req := httptest.NewRequest(http.MethodGet, "/delivery-methods", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var body struct {
		Data []openapi.DeliveryMethod `json:"data"`
		Meta openapi.PaginationMeta   `json:"meta"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(body.Data) != 1 || body.Data[0].Id != 1 {
		t.Fatalf("expected only the active method, got %+v", body.Data)
	}
}

func TestHandlers_CreateDeliveryQuote_Success(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "standard", Name: "Standard", Price: "300.00", IsActive: true})
	cart := newFakeCart()
	cart.setCart(1, &openapi.Cart{
		Items:    []openapi.CartItem{{ProductId: 1, Name: "Shoe", Price: "10.00", Quantity: 1, LineTotal: "10.00"}},
		Subtotal: "10.00",
	})
	r := newTestRouter(store, cart)

	body := bytes.NewBufferString(`{"delivery_method_id":1,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/delivery-quotes", body)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var quote openapi.DeliveryQuote
	decodeDataEnvelope(t, rec.Body.Bytes(), &quote)
	if quote.Cost != "300.00" || quote.DeliveryMethodId != 1 {
		t.Fatalf("unexpected quote: %+v", quote)
	}
}

func TestHandlers_CreateDeliveryQuote_EmptyCartReturns409(t *testing.T) {
	store := newFakeStore()
	store.add(MethodRecord{ID: 1, Code: "standard", Name: "Standard", Price: "300.00", IsActive: true})
	r := newTestRouter(store, newFakeCart())

	body := bytes.NewBufferString(`{"delivery_method_id":1,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/delivery-quotes", body)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusConflict, rec.Body.String())
	}
}

func TestHandlers_CreateDeliveryQuote_UnknownMethodReturns404(t *testing.T) {
	cart := newFakeCart()
	cart.setCart(1, &openapi.Cart{
		Items:    []openapi.CartItem{{ProductId: 1, Name: "Shoe", Price: "10.00", Quantity: 1, LineTotal: "10.00"}},
		Subtotal: "10.00",
	})
	r := newTestRouter(newFakeStore(), cart)

	body := bytes.NewBufferString(`{"delivery_method_id":404,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/delivery-quotes", body)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

func TestHandlers_CreateDeliveryQuote_ValidationReturns422(t *testing.T) {
	cart := newFakeCart()
	cart.setCart(1, &openapi.Cart{
		Items:    []openapi.CartItem{{ProductId: 1, Name: "Shoe", Price: "10.00", Quantity: 1, LineTotal: "10.00"}},
		Subtotal: "10.00",
	})
	r := newTestRouter(newFakeStore(), cart)

	body := bytes.NewBufferString(`{"delivery_method_id":0,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/delivery-quotes", body)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnprocessableEntity, rec.Body.String())
	}
}
