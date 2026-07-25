package content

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
// initData signing algorithm — see internal/catalog/handlers_test.go's
// identical helper for why this is duplicated rather than shared (it wraps
// an unexported concern local to each _test.go file, matching
// internal/auth's own convention).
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

func TestHandlers_ListPosts_RequiresInitData(t *testing.T) {
	store := newFakeStore()
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/posts", nil) // no Authorization header
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnauthorized, rec.Body.String())
	}
}

func TestHandlers_ListPosts_Success(t *testing.T) {
	store := newFakeStore()
	past := time.Now().Add(-time.Hour)
	seedPost(store, 1, "Hello", "hello", "body", &past, nil)
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/posts", nil)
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
	if len(items) != 1 || items[0].Slug != "hello" || meta.Total != 1 {
		t.Fatalf("unexpected response: items=%+v meta=%+v", items, meta)
	}
}

func TestHandlers_GetPost_Success(t *testing.T) {
	store := newFakeStore()
	past := time.Now().Add(-time.Hour)
	seedPost(store, 1, "Hello", "hello", "<p>hi</p>", &past, nil)
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/posts/hello", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var data struct {
		Slug     string `json:"slug"`
		BodyHtml string `json:"body_html"`
	}
	decodeDataEnvelope(t, rec.Body.Bytes(), &data)
	if data.Slug != "hello" || data.BodyHtml != "<p>hi</p>" {
		t.Fatalf("unexpected post data: %+v", data)
	}
}

func TestHandlers_GetPost_DraftReturns404(t *testing.T) {
	store := newFakeStore()
	seedPost(store, 1, "Draft", "draft", "body", nil, nil)
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/posts/draft", nil)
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

func TestHandlers_GetPost_NotFoundReturns404(t *testing.T) {
	store := newFakeStore()
	r := newTestRouter(store)

	req := httptest.NewRequest(http.MethodGet, "/posts/does-not-exist", nil)
	req.Header.Set("Authorization", "tma "+buildSignedInitData(t, testBotToken))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}
