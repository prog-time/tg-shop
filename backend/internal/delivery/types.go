// Package delivery is the Delivery Module (docs/architecture.md, Level 3 —
// Components of Backend API): active delivery methods and cost quoting (the
// `delivery` tag in docs/api/openapi.yaml). Writing delivery methods
// (create/update/deactivate) is a separate, not-yet-started admin task —
// this package has no write path onto `delivery_methods`.
//
// Quote is the one operation used two ways: the standalone, non-persisting
// `POST /delivery-quotes` preview (against the customer's *current* cart
// subtotal), and internally by internal/orders' checkout transaction (against
// the actual, stock-locked subtotal it just computed) to freeze
// delivery_name_snapshot/delivery_price_snapshot for real. Both call sites
// share this package's Service.Quote so the pricing rule is implemented
// exactly once — see service.go.
package delivery

import "encoding/json"

// MethodRecord mirrors a delivery_methods row (migration 00006).
type MethodRecord struct {
	ID       int64
	Code     string
	Name     string
	Price    string // numeric(12,2)::text — matches the Money wire format directly.
	Config   json.RawMessage
	IsActive bool
}

// Quote is the internal result of Service.Quote: a delivery method's frozen
// display name plus its final, config-adjusted cost for one subtotal. The
// public wire schema (openapi.DeliveryQuote, docs/api/openapi.yaml) has no
// `name` field — only `delivery_method_id`/`cost` — so this richer type
// exists specifically so internal/orders' checkout can also freeze the
// method's current name into delivery_name_snapshot without a second query
// against `delivery_methods` (see docs/architecture.md's Orders Module rule:
// "orders" calls "delivery" to compute cost).
type Quote struct {
	DeliveryMethodID int64
	Name             string
	Cost             string // Money
}

// Filter parametrizes ListActive (GET /delivery-methods).
type Filter struct {
	Page  int
	Limit int
}

// methodConfig is the subset of a delivery method's free-form `config` jsonb
// (docs/database.md: "e.g. free_from, weight brackets, region restrictions")
// this package actually implements. Judgment call (issue #8 guidance:
// "apply config-driven adjustments like free-over-threshold"): only the
// free-over-threshold rule is implemented for this MVP — weight brackets and
// region restrictions are left as future config keys this struct simply
// never reads, rather than failing or ignoring unknown keys.
type methodConfig struct {
	// FreeFrom is a Money-formatted string (matching the rest of the
	// contract's decimal convention): once the cart subtotal reaches this
	// amount, delivery becomes free for this method.
	FreeFrom *string `json:"free_from,omitempty"`
}
