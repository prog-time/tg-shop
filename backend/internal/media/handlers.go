package media

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/prog-time/tg-shop/backend/internal/auth"
	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// Handlers is the HTTP layer for the Media Module's implemented operations
// (the `media` tag in docs/api/openapi.yaml): decoding requests and encoding
// responses to match the contract's wire shapes and error envelope exactly.
// All business logic lives in Service; Handlers never touches PostgreSQL,
// Redis, or S3 directly.
//
// Handlers embeds openapi.Unimplemented so a *Handlers satisfies the full
// openapi.ServerInterface, required to hand it to
// openapi.ServerInterfaceWrapper below — the same pattern
// internal/catalog and internal/content use. deleteMedia is deliberately
// left on Unimplemented's 501 catch-all: it depends on reference-counting
// media against product images / post covers, which belongs to the
// not-yet-started admin catalog/content write tasks, not to this one.
type Handlers struct {
	openapi.Unimplemented

	Service *Service
	Log     *slog.Logger
}

func (h *Handlers) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

// Mount registers the Media Module's three implemented routes. Every
// operation in the `media` tag overrides the contract's top-level default
// `initData` security scheme with `adminJWT` (docs/api/openapi.yaml) — this
// is staff-only content management, never reachable by a storefront
// customer. On top of RequireAdminJWT, every route also applies
// auth.RequireRole("content_manager", "admin"): the contract has no explicit
// "Required role" line under the `media` tag the way admin
// catalog/content/settings operations do, but its description text ("Staff-
// only: product images and post covers are managed content") places it in
// exactly the same content-management bucket as every other operation that
// documents that same role pair — see auth.RequireRole's doc comment for the
// composition pattern. This is the first module to actually wire
// RequireRole into a real route.
func (h *Handlers) Mount(r chi.Router, jwtSecret []byte, adminRepo auth.AdminByIDLoader) {
	wrapper := &openapi.ServerInterfaceWrapper{
		Handler:          h,
		ErrorHandlerFunc: httpx.WriteParamBindError,
	}

	r.Group(func(staff chi.Router) {
		staff.Use(auth.RequireAdminJWT(jwtSecret, adminRepo))
		staff.Use(auth.RequireRole("content_manager", "admin"))
		staff.Post("/media/presigned-uploads", wrapper.CreatePresignedUpload)
		staff.Post("/media", wrapper.ConfirmMedia)
		staff.Get("/media/{mediaId}", wrapper.GetMedia)
	})
}

// decodeJSONBody decodes body into v. An empty body reports ok=true with a
// zero-valued v (Service's own field validation then reports the specific
// 422 for whatever's missing); any other decode failure writes the
// contract's 400 BadRequest envelope. Mirrors
// internal/auth/handlers.go's decodeJSONBody — re-declared here rather than
// shared, matching that file's own rationale for keeping wire-decoding
// package-local.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) (ok bool) {
	if r.Body == nil {
		return true
	}
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return true
		}
		httpx.WriteError(w, http.StatusBadRequest, httpx.ErrCodeValidation, "invalid JSON body")
		return false
	}
	return true
}

// CreatePresignedUpload implements openapi.ServerInterface
// (POST /media/presigned-uploads).
func (h *Handlers) CreatePresignedUpload(w http.ResponseWriter, r *http.Request) {
	identity, ok := auth.AdminIdentityFromContext(r.Context())
	if !ok {
		// Programmer error (mounted without RequireAdminJWT ahead of it);
		// fail closed, matching internal/auth's own handlers.
		httpx.WriteError(w, http.StatusUnauthorized, httpx.ErrCodeUnauthorized, "authentication required")
		return
	}

	var req openapi.PresignUploadRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}

	upload, err := h.Service.CreatePresignedUpload(r.Context(), req, identity.ID)
	if err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			httpx.WriteError(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidation, "validation failed",
				httpx.ErrorDetail{Field: ve.Field, Issue: ve.Issue})
			return
		}
		h.log().Error("create presigned upload failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteData(w, http.StatusCreated, upload)
}

// ConfirmMedia implements openapi.ServerInterface (POST /media).
func (h *Handlers) ConfirmMedia(w http.ResponseWriter, r *http.Request) {
	var req openapi.ConfirmMediaRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}

	m, err := h.Service.ConfirmMedia(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotIssued), errors.Is(err, ErrObjectMissing):
			httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound,
				"object_key was never issued by a presigned upload, or the object is not present in the bucket yet")
		case errors.Is(err, ErrAlreadyConfirmed):
			httpx.WriteError(w, http.StatusConflict, httpx.ErrCodeConflict, "object_key already confirmed as media")
		case errors.Is(err, ErrUploadViolatesDeclaredLimits):
			httpx.WriteError(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidation,
				"uploaded object exceeds the purpose's size limit, or its content-type does not match what was declared at presign time")
		default:
			h.log().Error("confirm media failed", "err", err)
			httpx.InternalError(w, r)
		}
		return
	}
	httpx.WriteData(w, http.StatusCreated, m)
}

// GetMedia implements openapi.ServerInterface (GET /media/{mediaId}).
func (h *Handlers) GetMedia(w http.ResponseWriter, r *http.Request, mediaId int64) {
	m, err := h.Service.GetMedia(r.Context(), mediaId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "media not found")
			return
		}
		h.log().Error("get media failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteData(w, http.StatusOK, m)
}

var _ openapi.ServerInterface = (*Handlers)(nil)
