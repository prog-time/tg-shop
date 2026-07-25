package cart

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

// Handlers is the HTTP layer for the Cart Module's five operations (the
// `cart` tag in docs/api/openapi.yaml): decoding requests and encoding
// responses to match the contract's wire shapes and error envelope exactly.
// All business logic lives in Service; Handlers never touches Redis or
// PostgreSQL directly.
//
// Handlers embeds openapi.Unimplemented so a *Handlers satisfies the full
// openapi.ServerInterface, required to hand it to
// openapi.ServerInterfaceWrapper below — the same pattern
// internal/catalog and internal/content use.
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

// Mount registers the Cart Module's five storefront routes, applying the
// contract's top-level default `initData` security scheme via
// auth.RequireInitData — the same middleware GET /me and the Catalog/
// Content Modules' routes already use. The authenticated customer is keyed
// by auth.TelegramUser.ID (see customerID below): cart never creates or
// reads a `users` row, it doesn't need one — Redis is keyed directly off the
// verified Telegram identity.
func (h *Handlers) Mount(r chi.Router, botToken string) {
	wrapper := &openapi.ServerInterfaceWrapper{
		Handler:          h,
		ErrorHandlerFunc: httpx.WriteParamBindError,
	}

	r.Group(func(storefront chi.Router) {
		storefront.Use(auth.RequireInitData(botToken))
		storefront.Get("/cart", wrapper.GetCart)
		storefront.Delete("/cart", wrapper.ClearCart)
		storefront.Post("/cart/items", wrapper.AddCartItem)
		storefront.Patch("/cart/items/{productId}", wrapper.UpdateCartItem)
		storefront.Delete("/cart/items/{productId}", wrapper.RemoveCartItem)
	})
}

// customerID reads the authenticated customer's Telegram id from context,
// attached by auth.RequireInitData.
func customerID(r *http.Request) (int64, bool) {
	u, ok := auth.TelegramUserFromContext(r.Context())
	if !ok {
		return 0, false
	}
	return u.ID, true
}

func writeAuthRequired(w http.ResponseWriter) {
	// Programmer error (a route mounted without RequireInitData ahead of
	// it) — fail closed, matching internal/auth's own handlers for the same
	// situation.
	httpx.WriteError(w, http.StatusUnauthorized, httpx.ErrCodeUnauthorized, "authentication required")
}

// decodeJSONBody decodes body into v. An empty body reports ok=true with a
// zero-valued v — Service's own field validation then reports the specific
// 422 for whatever's missing/zero — matching
// internal/auth/handlers.go's decodeJSONBody, re-declared here per that
// file's own rationale for keeping wire-decoding package-local.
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

// writeMutationError maps Service's sentinel/validation errors to the
// contract's documented status codes, shared by every mutating handler
// below.
func (h *Handlers) writeMutationError(w http.ResponseWriter, r *http.Request, err error) {
	var ve *ValidationError
	switch {
	case errors.As(err, &ve):
		httpx.WriteError(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidation, "validation failed",
			httpx.ErrorDetail{Field: ve.Field, Issue: ve.Issue})
	case errors.Is(err, ErrProductNotFound), errors.Is(err, ErrLineNotFound):
		httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "product not found")
	case errors.Is(err, ErrInsufficientStock):
		httpx.WriteError(w, http.StatusConflict, httpx.ErrCodeConflict, "requested quantity exceeds available stock")
	default:
		h.log().Error("cart mutation failed", "err", err)
		httpx.InternalError(w, r)
	}
}

// GetCart implements openapi.ServerInterface (GET /cart).
func (h *Handlers) GetCart(w http.ResponseWriter, r *http.Request) {
	custID, ok := customerID(r)
	if !ok {
		writeAuthRequired(w)
		return
	}
	cart, err := h.Service.GetCart(r.Context(), custID)
	if err != nil {
		h.log().Error("get cart failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteData(w, http.StatusOK, cart)
}

// ClearCart implements openapi.ServerInterface (DELETE /cart).
func (h *Handlers) ClearCart(w http.ResponseWriter, r *http.Request) {
	custID, ok := customerID(r)
	if !ok {
		writeAuthRequired(w)
		return
	}
	if err := h.Service.ClearCart(r.Context(), custID); err != nil {
		h.log().Error("clear cart failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// AddCartItem implements openapi.ServerInterface (POST /cart/items).
func (h *Handlers) AddCartItem(w http.ResponseWriter, r *http.Request) {
	custID, ok := customerID(r)
	if !ok {
		writeAuthRequired(w)
		return
	}
	var req openapi.AddCartItemRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}

	cart, err := h.Service.AddItem(r.Context(), custID, req.ProductId, req.Quantity)
	if err != nil {
		h.writeMutationError(w, r, err)
		return
	}
	httpx.WriteData(w, http.StatusOK, cart)
}

// UpdateCartItem implements openapi.ServerInterface
// (PATCH /cart/items/{productId}).
func (h *Handlers) UpdateCartItem(w http.ResponseWriter, r *http.Request, productId int64) {
	custID, ok := customerID(r)
	if !ok {
		writeAuthRequired(w)
		return
	}
	var req openapi.UpdateCartItemRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}

	cart, err := h.Service.UpdateItem(r.Context(), custID, productId, req.Quantity)
	if err != nil {
		h.writeMutationError(w, r, err)
		return
	}
	httpx.WriteData(w, http.StatusOK, cart)
}

// RemoveCartItem implements openapi.ServerInterface
// (DELETE /cart/items/{productId}).
func (h *Handlers) RemoveCartItem(w http.ResponseWriter, r *http.Request, productId int64) {
	custID, ok := customerID(r)
	if !ok {
		writeAuthRequired(w)
		return
	}
	cart, err := h.Service.RemoveItem(r.Context(), custID, productId)
	if err != nil {
		h.writeMutationError(w, r, err)
		return
	}
	httpx.WriteData(w, http.StatusOK, cart)
}

var _ openapi.ServerInterface = (*Handlers)(nil)
