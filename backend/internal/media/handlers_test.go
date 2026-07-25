package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/prog-time/tg-shop/backend/internal/auth"
)

// fakeAdminRepo is a minimal auth.AdminByIDLoader, local to this package's
// tests, so handler tests can exercise the real RequireAdminJWT/RequireRole
// middleware chain without a live Postgres connection — mirrors
// internal/auth's own fakeStore used the same way in that package's
// handlers_test.go.
type fakeAdminRepo struct {
	admins map[int64]*auth.AdminRecord
}

var errAdminNotFound = errors.New("test: admin not found")

func (f *fakeAdminRepo) GetAdminByID(_ context.Context, id int64) (*auth.AdminRecord, error) {
	a, ok := f.admins[id]
	if !ok {
		return nil, errAdminNotFound
	}
	return a, nil
}

const testJWTSecret = "test-jwt-secret-at-least-32-bytes-long"

func newTestRouter(t *testing.T, svc *Service, role string) (chi.Router, string) {
	t.Helper()
	repo := &fakeAdminRepo{admins: map[int64]*auth.AdminRecord{
		1: {ID: 1, Email: "staff@example.com", RoleCode: role, IsActive: true},
	}}
	token, err := auth.IssueAccessToken([]byte(testJWTSecret), 1, role, time.Now())
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}

	h := &Handlers{Service: svc}
	r := chi.NewRouter()
	h.Mount(r, []byte(testJWTSecret), repo)
	return r, token
}

func TestHandlers_CreatePresignedUpload_RequiresAdminJWT(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, &fakeStatObjecter{})
	r, _ := newTestRouter(t, svc, "content_manager")

	req := httptest.NewRequest(http.MethodPost, "/media/presigned-uploads", bytes.NewBufferString(`{}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnauthorized, rec.Body.String())
	}
}

func TestHandlers_CreatePresignedUpload_RequiresRole(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, &fakeStatObjecter{})
	r, token := newTestRouter(t, svc, "support") // not content_manager/admin

	req := httptest.NewRequest(http.MethodPost, "/media/presigned-uploads", bytes.NewBufferString(`{
		"filename": "x.jpg", "content_type": "image/jpeg", "size_bytes": 100, "purpose": "product_image"
	}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusForbidden, rec.Body.String())
	}
}

func TestHandlers_CreatePresignedUpload_Success(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{url: mustParseURL("https://media.example.com/tgshop-media/x.jpg")}, &fakeStatObjecter{})
	r, token := newTestRouter(t, svc, "content_manager")

	req := httptest.NewRequest(http.MethodPost, "/media/presigned-uploads", bytes.NewBufferString(`{
		"filename": "x.jpg", "content_type": "image/jpeg", "size_bytes": 100, "purpose": "product_image"
	}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusCreated, rec.Body.String())
	}
	var body struct {
		Data struct {
			ObjectKey string `json:"object_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON body: %v, raw: %s", err, rec.Body.String())
	}
	if body.Data.ObjectKey == "" {
		t.Fatalf("expected a populated object_key, got %+v", body)
	}
}

func TestHandlers_CreatePresignedUpload_ValidationErrorReturns422(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, &fakeStatObjecter{})
	r, token := newTestRouter(t, svc, "admin")

	req := httptest.NewRequest(http.MethodPost, "/media/presigned-uploads", bytes.NewBufferString(`{
		"filename": "x.gif", "content_type": "image/gif", "size_bytes": 100, "purpose": "product_image"
	}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusUnprocessableEntity, rec.Body.String())
	}
}

func TestHandlers_ConfirmMedia_NotIssuedReturns404(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, &fakeStatObjecter{})
	r, token := newTestRouter(t, svc, "content_manager")

	req := httptest.NewRequest(http.MethodPost, "/media", bytes.NewBufferString(`{"object_key": "product_image/never-issued.jpg"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

func TestHandlers_GetMedia_NotFoundReturns404(t *testing.T) {
	svc := newTestService(t, newFakeStore(), &fakePresigner{}, &fakeStatObjecter{})
	r, token := newTestRouter(t, svc, "admin")

	req := httptest.NewRequest(http.MethodGet, "/media/999", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

func TestHandlers_GetMedia_Success(t *testing.T) {
	store := newFakeStore()
	rec2, err := store.InsertMedia(context.Background(), InsertMediaParams{Bucket: "tgshop-media", ObjectKey: "product_image/y.jpg", ContentType: "image/jpeg", SizeBytes: 5})
	if err != nil {
		t.Fatalf("seed media: %v", err)
	}
	svc := newTestService(t, store, &fakePresigner{}, &fakeStatObjecter{})
	r, token := newTestRouter(t, svc, "admin")

	req := httptest.NewRequest(http.MethodGet, "/media/"+itoa(rec2.ID), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
}

func itoa(id int64) string {
	return strconv.FormatInt(id, 10)
}
