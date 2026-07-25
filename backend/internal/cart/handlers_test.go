package cart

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
)

// buildSignedInitData independently replicates Telegram's documented
// initData signing algorithm, the same way internal/catalog's own
// handlers_test.go does (duplicated per-package rather than shared, per
// that file's own doc comment).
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

func newTestRouter(t *testing.T, products *fakeProductStore) chi.Router {
	t.Helper()
	rdb, _ := newTestRedis(t)
	svc := &Service{Redis: rdb, Products: products, TTL: time.Hour}
	h := &Handlers{Service: svc}
	r := chi.NewRouter()
	h.Mount(r, testBotToken)
	return r
}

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

func TestHandlers_GetCart_RequiresInitData(t *testing.T) {
	r := newTestRouter(t, newFakeProductStore())

	req := httptest.NewRequest(http.MethodGet, "/cart", nil) // no Authorization header
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnauthorized, rec.Body.String())
	}
}

func TestHandlers_GetCart_EmptyCartReturns200(t *testing.T) {
	r := newTestRouter(t, newFakeProductStore())

	req := httptest.NewRequest(http.MethodGet, "/cart", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var data struct {
		Items []any `json:"items"`
	}
	decodeDataEnvelope(t, rec.Body.Bytes(), &data)
	if len(data.Items) != 0 {
		t.Fatalf("expected an empty cart, got %+v", data.Items)
	}
}

func TestHandlers_AddCartItem_Success(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	r := newTestRouter(t, products)

	body := bytes.NewBufferString(`{"product_id": 1, "quantity": 2}`)
	req := httptest.NewRequest(http.MethodPost, "/cart/items", body)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var data struct {
		Items []struct {
			Quantity int `json:"quantity"`
		} `json:"items"`
		Subtotal string `json:"subtotal"`
	}
	decodeDataEnvelope(t, rec.Body.Bytes(), &data)
	if len(data.Items) != 1 || data.Items[0].Quantity != 2 || data.Subtotal != "20.00" {
		t.Fatalf("unexpected cart: %+v", data)
	}
}

func TestHandlers_AddCartItem_UnknownProductReturns404(t *testing.T) {
	r := newTestRouter(t, newFakeProductStore())

	body := bytes.NewBufferString(`{"product_id": 999, "quantity": 1}`)
	req := httptest.NewRequest(http.MethodPost, "/cart/items", body)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

func TestHandlers_AddCartItem_ExceedsStockReturns409(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 1, IsActive: true}
	r := newTestRouter(t, products)

	body := bytes.NewBufferString(`{"product_id": 1, "quantity": 5}`)
	req := httptest.NewRequest(http.MethodPost, "/cart/items", body)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusConflict, rec.Body.String())
	}
}

func TestHandlers_AddCartItem_ZeroQuantityReturns422(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 5, IsActive: true}
	r := newTestRouter(t, products)

	body := bytes.NewBufferString(`{"product_id": 1, "quantity": 0}`)
	req := httptest.NewRequest(http.MethodPost, "/cart/items", body)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnprocessableEntity, rec.Body.String())
	}
}

func TestHandlers_UpdateCartItem_SetsAbsoluteQuantity(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	r := newTestRouter(t, products)
	auth := "tma " + buildSignedInitData(t, testBotToken, 1)

	addReq := httptest.NewRequest(http.MethodPost, "/cart/items", bytes.NewBufferString(`{"product_id": 1, "quantity": 5}`))
	addReq.Header.Set("Authorization", auth)
	addRec := httptest.NewRecorder()
	r.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusOK {
		t.Fatalf("seed AddCartItem: status = %d, body=%s", addRec.Code, addRec.Body.String())
	}

	updReq := httptest.NewRequest(http.MethodPatch, "/cart/items/1", bytes.NewBufferString(`{"quantity": 2}`))
	updReq.Header.Set("Authorization", auth)
	updRec := httptest.NewRecorder()
	r.ServeHTTP(updRec, updReq)

	if updRec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", updRec.Code, http.StatusOK, updRec.Body.String())
	}
	var data struct {
		Items []struct {
			Quantity int `json:"quantity"`
		} `json:"items"`
	}
	decodeDataEnvelope(t, updRec.Body.Bytes(), &data)
	if len(data.Items) != 1 || data.Items[0].Quantity != 2 {
		t.Fatalf("expected quantity to be set to exactly 2, got %+v", data.Items)
	}
}

func TestHandlers_UpdateCartItem_LineNotInCartReturns404(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	r := newTestRouter(t, products)

	req := httptest.NewRequest(http.MethodPatch, "/cart/items/1", bytes.NewBufferString(`{"quantity": 2}`))
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

func TestHandlers_RemoveCartItem_Success(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	r := newTestRouter(t, products)
	auth := "tma " + buildSignedInitData(t, testBotToken, 1)

	addReq := httptest.NewRequest(http.MethodPost, "/cart/items", bytes.NewBufferString(`{"product_id": 1, "quantity": 1}`))
	addReq.Header.Set("Authorization", auth)
	addRec := httptest.NewRecorder()
	r.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusOK {
		t.Fatalf("seed AddCartItem: status = %d, body=%s", addRec.Code, addRec.Body.String())
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/cart/items/1", nil)
	delReq.Header.Set("Authorization", auth)
	delRec := httptest.NewRecorder()
	r.ServeHTTP(delRec, delReq)

	if delRec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", delRec.Code, http.StatusOK, delRec.Body.String())
	}
	var data struct {
		Items []any `json:"items"`
	}
	decodeDataEnvelope(t, delRec.Body.Bytes(), &data)
	if len(data.Items) != 0 {
		t.Fatalf("expected the cart to be empty after removal, got %+v", data.Items)
	}
}

func TestHandlers_ClearCart_Returns204(t *testing.T) {
	r := newTestRouter(t, newFakeProductStore())

	req := httptest.NewRequest(http.MethodDelete, "/cart", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNoContent, rec.Body.String())
	}
}

func TestHandlers_Cart_IsPerCustomer(t *testing.T) {
	products := newFakeProductStore()
	products.products[1] = ProductSnapshot{ID: 1, Name: "Shoe", Price: "10.00", Stock: 100, IsActive: true}
	r := newTestRouter(t, products)

	addReq := httptest.NewRequest(http.MethodPost, "/cart/items", bytes.NewBufferString(`{"product_id": 1, "quantity": 1}`))
	addReq.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 1))
	addRec := httptest.NewRecorder()
	r.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusOK {
		t.Fatalf("seed AddCartItem for customer 1: status = %d, body=%s", addRec.Code, addRec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/cart", nil)
	getReq.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken, 2))
	getRec := httptest.NewRecorder()
	r.ServeHTTP(getRec, getReq)

	var data struct {
		Items []any `json:"items"`
	}
	decodeDataEnvelope(t, getRec.Body.Bytes(), &data)
	if len(data.Items) != 0 {
		t.Fatalf("expected customer 2's cart to be empty (customer 1's items must not leak), got %+v", data.Items)
	}
}
