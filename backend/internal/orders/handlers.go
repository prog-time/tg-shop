package orders

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/prog-time/tg-shop/backend/internal/auth"
	"github.com/prog-time/tg-shop/backend/internal/delivery"
	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// Handlers is the HTTP layer for the Orders Module's three operations (the
// `orders` tag in docs/api/openapi.yaml): decoding requests and encoding
// responses to match the contract's wire shapes and error envelope exactly.
// All business logic lives in Service; Handlers never touches PostgreSQL or
// Redis directly.
//
// Handlers embeds openapi.Unimplemented so a *Handlers satisfies the full
// openapi.ServerInterface, required to hand it to
// openapi.ServerInterfaceWrapper below — the same pattern every prior
// module (auth, catalog, content, cart, media, delivery) uses.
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

// Mount registers the Orders Module's three storefront routes on r, applying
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
		storefront.Post("/orders", wrapper.CreateOrder)
		storefront.Get("/orders", wrapper.ListMyOrders)
		storefront.Get("/orders/{orderId}", wrapper.GetMyOrder)
	})
}

func telegramUser(r *http.Request) (auth.TelegramUser, bool) {
	return auth.TelegramUserFromContext(r.Context())
}

func writeAuthRequired(w http.ResponseWriter) {
	// Programmer error (a route mounted without RequireInitData ahead of
	// it) — fail closed, matching every other module's identical handler.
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

// CreateOrder implements openapi.ServerInterface (POST /orders).
func (h *Handlers) CreateOrder(w http.ResponseWriter, r *http.Request) {
	tgUser, ok := telegramUser(r)
	if !ok {
		writeAuthRequired(w)
		return
	}

	var req openapi.CreateOrderRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}

	order, err := h.Service.CreateOrder(r.Context(), tgUser, req)
	if err != nil {
		h.writeCreateOrderError(w, r, err)
		return
	}
	httpx.WriteData(w, http.StatusCreated, order)
}

func (h *Handlers) writeCreateOrderError(w http.ResponseWriter, r *http.Request, err error) {
	var ve *ValidationError
	switch {
	case errors.As(err, &ve):
		httpx.WriteError(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidation, "validation failed",
			httpx.ErrorDetail{Field: ve.Field, Issue: ve.Issue})
	case errors.Is(err, ErrCartEmpty):
		httpx.WriteError(w, http.StatusConflict, httpx.ErrCodeConflict, "cart is empty")
	case errors.Is(err, ErrInsufficientStock):
		httpx.WriteError(w, http.StatusConflict, httpx.ErrCodeConflict, "stock is insufficient for one or more lines")
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "payment method not found")
	case errors.Is(err, delivery.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "delivery method not found")
	default:
		h.log().Error("create order failed", "err", err)
		httpx.InternalError(w, r)
	}
}

// ListMyOrders implements openapi.ServerInterface (GET /orders).
func (h *Handlers) ListMyOrders(w http.ResponseWriter, r *http.Request, params openapi.ListMyOrdersParams) {
	tgUser, ok := telegramUser(r)
	if !ok {
		writeAuthRequired(w)
		return
	}

	result, err := h.Service.ListMyOrders(r.Context(), tgUser, params)
	if err != nil {
		h.log().Error("list my orders failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteList(w, http.StatusOK, result.Items, result.Meta)
}

// GetMyOrder implements openapi.ServerInterface (GET /orders/{orderId}).
func (h *Handlers) GetMyOrder(w http.ResponseWriter, r *http.Request, orderId int64) {
	tgUser, ok := telegramUser(r)
	if !ok {
		writeAuthRequired(w)
		return
	}

	order, err := h.Service.GetMyOrder(r.Context(), tgUser, orderId)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "order not found")
		case errors.Is(err, ErrForbidden):
			httpx.WriteError(w, http.StatusForbidden, httpx.ErrCodeForbidden, "this order does not belong to you")
		default:
			h.log().Error("get my order failed", "err", err)
			httpx.InternalError(w, r)
		}
		return
	}
	httpx.WriteData(w, http.StatusOK, order)
}

var _ openapi.ServerInterface = (*Handlers)(nil)
