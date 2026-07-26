package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// ErrCartEmpty is createDeliveryQuote's documented 409 — there is nothing to
// quote against an empty cart.
var ErrCartEmpty = errors.New("delivery: cart is empty")

// ValidationError signals a caller-supplied field failed contract
// validation, matching cart.ValidationError's discipline (Handlers map this
// to the unified 422 VALIDATION_ERROR envelope).
type ValidationError struct {
	Field string
	Issue string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Issue) }

// CartReader is the minimal capability Service.CreateQuote needs from the
// Cart Module: the customer's current, live-priced cart (for its Subtotal
// and to detect "empty"). *cart.Service satisfies this — the standalone
// `POST /delivery-quotes` preview intentionally reuses cart's own live
// pricing rather than re-deriving a subtotal here, since that is exactly
// what GET /cart already computes (see cart.Service.GetCart/buildWire).
// internal/orders' checkout does NOT go through this path: it computes its
// own stock-locked subtotal and calls Service.Quote directly (see that
// method below).
type CartReader interface {
	GetCart(ctx context.Context, customerID int64) (*openapi.Cart, error)
}

// Service implements the Delivery Module's business logic: listing active
// delivery methods and quoting cost (the free-over-threshold rule, see
// Quote). HTTP decoding/encoding lives in handlers.go; Service never touches
// net/http.
type Service struct {
	Repo Store
	Cart CartReader
}

// ListResult is ListMethods' return shape: the wire items plus pagination
// meta.
type ListResult struct {
	Items []openapi.DeliveryMethod
	Meta  openapi.PaginationMeta
}

// ListMethods implements GET /delivery-methods.
func (s *Service) ListMethods(ctx context.Context, params openapi.ListDeliveryMethodsParams) (*ListResult, error) {
	f := Filter{
		Page:  httpx.NormalizePage(params.Page),
		Limit: httpx.NormalizeLimit(params.Limit),
	}
	records, total, err := s.Repo.ListActive(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("list delivery methods: %w", err)
	}

	items := make([]openapi.DeliveryMethod, 0, len(records))
	for _, rec := range records {
		items = append(items, methodToWire(rec))
	}
	return &ListResult{
		Items: items,
		Meta:  openapi.PaginationMeta{Page: f.Page, Limit: f.Limit, Total: total, TotalPages: httpx.TotalPages(total, f.Limit)},
	}, nil
}

// validateAddress applies the contract's required-field validation for
// Address (docs/api/openapi.yaml: country/city/street/building are
// required, non-empty strings). Duplicated in internal/orders (CreateOrder
// takes the same Address shape) rather than shared — four lines, no package
// in this codebase yet owns request-shape validation centrally.
func validateAddress(a openapi.Address) *ValidationError {
	switch {
	case strings.TrimSpace(a.Country) == "":
		return &ValidationError{Field: "address.country", Issue: "must not be empty"}
	case strings.TrimSpace(a.City) == "":
		return &ValidationError{Field: "address.city", Issue: "must not be empty"}
	case strings.TrimSpace(a.Street) == "":
		return &ValidationError{Field: "address.street", Issue: "must not be empty"}
	case strings.TrimSpace(a.Building) == "":
		return &ValidationError{Field: "address.building", Issue: "must not be empty"}
	}
	return nil
}

// CreateQuote implements POST /delivery-quotes: the standalone, non-
// persisting preview against the authenticated customer's *current* cart
// (docs/api/openapi.yaml: "recomputed for real at checkout and frozen into
// the order snapshot then" — that "for real" recomputation is Service.Quote,
// called directly by internal/orders, not this method).
func (s *Service) CreateQuote(ctx context.Context, customerID int64, req openapi.DeliveryQuoteRequest) (*openapi.DeliveryQuote, error) {
	if req.DeliveryMethodId < 1 {
		return nil, &ValidationError{Field: "delivery_method_id", Issue: "must be a positive integer"}
	}
	if ve := validateAddress(req.Address); ve != nil {
		return nil, ve
	}

	cart, err := s.Cart.GetCart(ctx, customerID)
	if err != nil {
		return nil, fmt.Errorf("load cart: %w", err)
	}
	if len(cart.Items) == 0 {
		return nil, ErrCartEmpty
	}

	quote, err := s.Quote(ctx, req.DeliveryMethodId, cart.Subtotal)
	if err != nil {
		return nil, err
	}
	return &openapi.DeliveryQuote{DeliveryMethodId: quote.DeliveryMethodID, Cost: quote.Cost}, nil
}

// Quote computes a delivery method's frozen name and final cost for
// cartSubtotal (a Money-formatted string), applying the free-over-threshold
// rule from the method's `config` (see methodConfig's doc comment). This is
// the one operation shared by CreateQuote (above) and internal/orders'
// checkout transaction — see this package's doc comment.
//
// Malformed/unrecognized `config` content is treated as "no adjustments"
// rather than failing the quote: `config` is free-form jsonb an admin task
// (not yet started) will eventually validate on write; a quote request must
// not 500 because of it.
func (s *Service) Quote(ctx context.Context, deliveryMethodID int64, cartSubtotal string) (*Quote, error) {
	dm, err := s.Repo.GetActiveByID(ctx, deliveryMethodID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("load delivery method %d: %w", deliveryMethodID, err)
	}

	cost, err := computeCost(dm.Price, dm.Config, cartSubtotal)
	if err != nil {
		return nil, fmt.Errorf("compute delivery cost: %w", err)
	}
	return &Quote{DeliveryMethodID: dm.ID, Name: dm.Name, Cost: cost}, nil
}

func computeCost(price string, rawConfig json.RawMessage, cartSubtotal string) (string, error) {
	priceCents, err := moneyToCents(price)
	if err != nil {
		return "", fmt.Errorf("parse delivery method price: %w", err)
	}

	if len(rawConfig) > 0 {
		var cfg methodConfig
		if err := json.Unmarshal(rawConfig, &cfg); err == nil && cfg.FreeFrom != nil {
			thresholdCents, err := moneyToCents(*cfg.FreeFrom)
			if err == nil {
				subtotalCents, err := moneyToCents(cartSubtotal)
				if err == nil && subtotalCents >= thresholdCents {
					return "0.00", nil
				}
			}
		}
	}
	return centsToMoney(priceCents), nil
}
