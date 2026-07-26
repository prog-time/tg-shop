package orders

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

	"github.com/prog-time/tg-shop/backend/internal/delivery"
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

func newTestRouter(d *testDeps) chi.Router {
	h := &Handlers{Service: d.svc}
	r := chi.NewRouter()
	h.Mount(r, testBotToken)
	return r
}

func authHeader(t *testing.T, telegramID int64) string {
	return "tma " + buildSignedInitData(t, testBotToken, telegramID)
}

func TestHandlers_CreateOrder_RequiresInitData(t *testing.T) {
	r := newTestRouter(newTestDeps())

	req := httptest.NewRequest(http.MethodPost, "/orders", bytes.NewBufferString(`{}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnauthorized, rec.Body.String())
	}
}

func TestHandlers_CreateOrder_Success(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "50.00"})
	d.cart.setItems(1, map[int64]int{1: 2})
	r := newTestRouter(d)

	body := bytes.NewBufferString(`{"delivery_method_id":1,"payment_method_id":1,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/orders", body)
	req.Header.Set("Authorization", authHeader(t, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusCreated, rec.Body.String())
	}
	var data struct {
		Id     int64  `json:"id"`
		Total  string `json:"total"`
		Status string `json:"status"`
		Number string `json:"number"`
	}
	decodeDataEnvelope(t, rec.Body.Bytes(), &data)
	if data.Total != "70.00" || data.Status != "pending_payment" {
		t.Fatalf("unexpected order: %+v", data)
	}
	if data.Number != OrderNumber(data.Id) {
		t.Fatalf("number = %s, want %s", data.Number, OrderNumber(data.Id))
	}
}

func TestHandlers_CreateOrder_EmptyCartReturns409(t *testing.T) {
	d := newTestDeps()
	r := newTestRouter(d)

	body := bytes.NewBufferString(`{"delivery_method_id":1,"payment_method_id":1,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/orders", body)
	req.Header.Set("Authorization", authHeader(t, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusConflict, rec.Body.String())
	}
}

func TestHandlers_CreateOrder_InsufficientStockReturns409(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 1, IsActive: true})
	d.cart.setItems(1, map[int64]int{1: 5})
	r := newTestRouter(d)

	body := bytes.NewBufferString(`{"delivery_method_id":1,"payment_method_id":1,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/orders", body)
	req.Header.Set("Authorization", authHeader(t, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusConflict, rec.Body.String())
	}
}

func TestHandlers_CreateOrder_ValidationReturns422(t *testing.T) {
	d := newTestDeps()
	d.cart.setItems(1, map[int64]int{1: 1})
	r := newTestRouter(d)

	body := bytes.NewBufferString(`{"delivery_method_id":0,"payment_method_id":1,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/orders", body)
	req.Header.Set("Authorization", authHeader(t, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnprocessableEntity, rec.Body.String())
	}
}

func TestHandlers_CreateOrder_UnknownDeliveryMethodReturns404(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.cart.setItems(1, map[int64]int{1: 1})
	r := newTestRouter(d)

	body := bytes.NewBufferString(`{"delivery_method_id":404,"payment_method_id":1,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	req := httptest.NewRequest(http.MethodPost, "/orders", body)
	req.Header.Set("Authorization", authHeader(t, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

func TestHandlers_GetMyOrder_IDORReturns403(t *testing.T) {
	d := newTestDeps()
	d.store.addProduct(ProductLockRecord{ID: 1, CategoryID: 10, Name: "Shoe", Price: "10.00", Stock: 10, IsActive: true})
	d.store.addPaymentMethod(PaymentMethodRecord{ID: 1, Name: "YooKassa", IsActive: true})
	d.deliv.add(delivery.Quote{DeliveryMethodID: 1, Name: "Standard", Cost: "0.00"})
	d.cart.setItems(1, map[int64]int{1: 1})
	r := newTestRouter(d)

	createBody := bytes.NewBufferString(`{"delivery_method_id":1,"payment_method_id":1,"address":{"country":"RU","city":"Moscow","street":"Tverskaya","building":"1"}}`)
	createReq := httptest.NewRequest(http.MethodPost, "/orders", createBody)
	createReq.Header.Set("Authorization", authHeader(t, 1))
	createRec := httptest.NewRecorder()
	r.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("seed CreateOrder: status = %d, body=%s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Id int64 `json:"id"`
	}
	decodeDataEnvelope(t, createRec.Body.Bytes(), &created)

	getReq := httptest.NewRequest(http.MethodGet, "/orders/"+strconv.FormatInt(created.Id, 10), nil)
	getReq.Header.Set("Authorization", authHeader(t, 999)) // a different customer
	getRec := httptest.NewRecorder()
	r.ServeHTTP(getRec, getReq)

	if getRec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d, body=%s", getRec.Code, http.StatusForbidden, getRec.Body.String())
	}
}

func TestHandlers_GetMyOrder_UnknownReturns404(t *testing.T) {
	r := newTestRouter(newTestDeps())

	req := httptest.NewRequest(http.MethodGet, "/orders/999", nil)
	req.Header.Set("Authorization", authHeader(t, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

func TestHandlers_ListMyOrders_RequiresInitData(t *testing.T) {
	r := newTestRouter(newTestDeps())

	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnauthorized, rec.Body.String())
	}
}

func TestHandlers_ListMyOrders_EmptyReturns200(t *testing.T) {
	r := newTestRouter(newTestDeps())

	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	req.Header.Set("Authorization", authHeader(t, 1))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var body struct {
		Data []any `json:"data"`
		Meta struct {
			Total int `json:"total"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(body.Data) != 0 || body.Meta.Total != 0 {
		t.Fatalf("expected an empty order list, got %+v", body)
	}
}
