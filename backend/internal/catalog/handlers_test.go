package catalog

import (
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
// initData signing algorithm, the same way internal/auth's own
// initdata_test.go does (see that file's doc comment) — duplicated here
// rather than imported since it is an unexported test helper local to the
// auth package.
func buildSignedInitData(t *testing.T, botToken string) string {
	t.Helper()
	fields := map[string]string{
		"auth_date": strconv.FormatInt(time.Now().Unix(), 10),
		"user":      `{"id":42,"first_name":"Test"}`,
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

func newTestRouter(store *fakeStore) chi.Router {
	svc := &Service{Repo: store, PublicMediaBaseURL: "https://media.example.com"}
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

func decodeListEnvelope(t *testing.T, body []byte, data any, meta any) {
	t.Helper()
	var envelope struct {
		Data json.RawMessage `json:"data"`
		Meta json.RawMessage `json:"meta"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("invalid envelope JSON: %v, raw: %s", err, body)
	}
	if err := json.Unmarshal(envelope.Data, data); err != nil {
		t.Fatalf("invalid data payload: %v, raw: %s", err, envelope.Data)
	}
	if err := json.Unmarshal(envelope.Meta, meta); err != nil {
		t.Fatalf("invalid meta payload: %v, raw: %s", err, envelope.Meta)
	}
}

func TestHandlers_ListCategories_RequiresInitData(t *testing.T) {
	store := newFakeStore()
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/categories", nil) // no Authorization header
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnauthorized, rec.Body.String())
	}
}

func TestHandlers_ListCategories_Success(t *testing.T) {
	store := newFakeStore()
	seedCategory(store, 1, nil, "Shoes", "shoes", 1)
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/categories", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}

	var items []struct {
		Slug string `json:"slug"`
	}
	var meta struct {
		Total int `json:"total"`
	}
	decodeListEnvelope(t, rec.Body.Bytes(), &items, &meta)
	if len(items) != 1 || items[0].Slug != "shoes" || meta.Total != 1 {
		t.Fatalf("unexpected response: items=%+v meta=%+v", items, meta)
	}
}

func TestHandlers_GetCategory_NotFoundReturns404Envelope(t *testing.T) {
	store := newFakeStore()
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/categories/does-not-exist", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON body: %v", err)
	}
	if body.Error.Code != "NOT_FOUND" {
		t.Fatalf("error code = %q, want NOT_FOUND", body.Error.Code)
	}
}

func TestHandlers_GetCategoryFacets_Success(t *testing.T) {
	store := newFakeStore()
	seedCategory(store, 1, nil, "Shoes", "shoes", 1)
	store.priceRangeByCategory[1] = PriceRange{Min: "5.00", Max: "99.00"}
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/categories/shoes/facets", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var data struct {
		Facets     []any `json:"facets"`
		PriceRange struct {
			Min string `json:"min"`
			Max string `json:"max"`
		} `json:"price_range"`
	}
	decodeDataEnvelope(t, rec.Body.Bytes(), &data)
	if data.PriceRange.Min != "5.00" || data.PriceRange.Max != "99.00" {
		t.Fatalf("unexpected price_range: %+v", data.PriceRange)
	}
}

func TestHandlers_ListProducts_ValidationErrorReturns400(t *testing.T) {
	store := newFakeStore()
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/products?price_gte=not-a-price", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Details []struct {
				Field string `json:"field"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON body: %v", err)
	}
	if body.Error.Code != "VALIDATION_ERROR" || len(body.Error.Details) != 1 || body.Error.Details[0].Field != "price_gte" {
		t.Fatalf("unexpected error body: %+v", body)
	}
}

func TestHandlers_ListProducts_MalformedPageParamReturns400ViaParamBinder(t *testing.T) {
	// Regression: an unparseable `page` must be caught by
	// openapi.ServerInterfaceWrapper's binder (httpx.WriteParamBindError)
	// before Service ever sees it, not silently coerced to the zero value.
	store := newFakeStore()
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/products?page=not-a-number", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
}

func TestHandlers_GetProduct_Success(t *testing.T) {
	store := newFakeStore()
	seedProduct(store, 1, 1, "Shoe", "shoe", "10.00", 1, nil, time.Now())
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/products/shoe", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var data struct {
		Slug  string `json:"slug"`
		Price string `json:"price"`
	}
	decodeDataEnvelope(t, rec.Body.Bytes(), &data)
	if data.Slug != "shoe" || data.Price != "10.00" {
		t.Fatalf("unexpected product data: %+v", data)
	}
}

func TestHandlers_GetProduct_NotFoundReturns404(t *testing.T) {
	store := newFakeStore()
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/products/does-not-exist", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}
