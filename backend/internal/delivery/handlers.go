package delivery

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

// Handlers is the HTTP layer for the Delivery Module's two operations (the
// `delivery` tag in docs/api/openapi.yaml). See catalog.Handlers' doc
// comment for why it embeds openapi.Unimplemented and uses
// openapi.ServerInterfaceWrapper for parameter binding — this package
// follows the exact same pattern.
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

// Mount registers the Delivery Module's two storefront routes on r, applying
// the contract's top-level default `initData` security scheme via
// auth.RequireInitData — the same middleware every other storefront module
// uses.
func (h *Handlers) Mount(r chi.Router, botToken string) {
	wrapper := &openapi.ServerInterfaceWrapper{
		Handler:          h,
		ErrorHandlerFunc: httpx.WriteParamBindError,
	}

	r.Group(func(storefront chi.Router) {
		storefront.Use(auth.RequireInitData(botToken))
		storefront.Get("/delivery-methods", wrapper.ListDeliveryMethods)
		storefront.Post("/delivery-quotes", wrapper.CreateDeliveryQuote)
	})
}

func customerID(r *http.Request) (int64, bool) {
	u, ok := auth.TelegramUserFromContext(r.Context())
	if !ok {
		return 0, false
	}
	return u.ID, true
}

func writeAuthRequired(w http.ResponseWriter) {
	httpx.WriteError(w, http.StatusUnauthorized, httpx.ErrCodeUnauthorized, "authentication required")
}

// decodeJSONBody mirrors internal/cart/handlers.go's helper of the same
// name, re-declared here per that file's own rationale for keeping
// wire-decoding package-local.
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

// ListDeliveryMethods implements openapi.ServerInterface (GET /delivery-methods).
func (h *Handlers) ListDeliveryMethods(w http.ResponseWriter, r *http.Request, params openapi.ListDeliveryMethodsParams) {
	result, err := h.Service.ListMethods(r.Context(), params)
	if err != nil {
		h.log().Error("list delivery methods failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteList(w, http.StatusOK, result.Items, result.Meta)
}

// CreateDeliveryQuote implements openapi.ServerInterface (POST /delivery-quotes).
func (h *Handlers) CreateDeliveryQuote(w http.ResponseWriter, r *http.Request) {
	custID, ok := customerID(r)
	if !ok {
		writeAuthRequired(w)
		return
	}
	var req openapi.DeliveryQuoteRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}

	quote, err := h.Service.CreateQuote(r.Context(), custID, req)
	if err != nil {
		var ve *ValidationError
		switch {
		case errors.As(err, &ve):
			httpx.WriteError(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidation, "validation failed",
				httpx.ErrorDetail{Field: ve.Field, Issue: ve.Issue})
		case errors.Is(err, ErrNotFound):
			httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "delivery method not found")
		case errors.Is(err, ErrCartEmpty):
			httpx.WriteError(w, http.StatusConflict, httpx.ErrCodeConflict, "cart is empty — nothing to quote")
		default:
			h.log().Error("create delivery quote failed", "err", err)
			httpx.InternalError(w, r)
		}
		return
	}
	httpx.WriteData(w, http.StatusOK, quote)
}

var _ openapi.ServerInterface = (*Handlers)(nil)
