// Package orders is the Orders Module (docs/architecture.md, Level 3 —
// Components of Backend API): checkout (the `orders` tag in
// docs/api/openapi.yaml) — assembling the customer's cart into a persisted
// order inside a single Postgres transaction (stock lock + decrement,
// delivery quote via internal/delivery, item/delivery/payment-method
// snapshots, the transactional-outbox event) — plus listing/reading the
// authenticated customer's own orders.
//
// Payment initiation (`POST /orders/{orderId}/payments`, the `payment` tag)
// and admin order-status transitions are separate, not-yet-started tasks
// (#9, #10). This package only ever writes an order in `pending_payment` —
// migration 00013_orders_status_contract_alignment.sql's own doc comment
// explains why that is the only valid initial status now that
// payment_methods has no cash-on-delivery provider. Reading a payment
// method's row here (GetActivePaymentMethod, repo.go) is only ever to freeze
// its display name onto the order snapshot — this package never talks to a
// payment provider, that's the Payment Module's job.
//
// Per docs/architecture.md's L3 rule ("api никогда не публикует в RabbitMQ
// напрямую из HTTP-хендлера"), this package only ever INSERTs into `outbox`
// inside the checkout transaction — it never touches RabbitMQ. The relay
// that publishes outbox rows and the notifications consumer are a separate
// agent's half of issue #8 (internal/worker, not touched here).
package orders

import (
	"encoding/json"
	"time"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// ProductLockRecord is a products row locked FOR UPDATE inside
// Service.CreateOrder's checkout transaction: everything needed to validate
// stock, price the line, and later resolve its attribute snapshot.
// Attributes is the raw `attributes` JSONB decoded one level — keys are
// field_definition_id (decimal strings), values are still-raw JSON, mirrors
// catalog.ProductRecord.Attributes exactly (see dto.go's
// buildAttributeSnapshots for how each value is decoded further).
type ProductLockRecord struct {
	ID         int64
	CategoryID int64
	Name       string
	Price      string // numeric(12,2)::text — matches the Money wire format directly.
	Stock      int
	IsActive   bool
	Attributes map[string]json.RawMessage
}

// FieldDefinitionRecord mirrors a field_definitions row — this package's own
// narrow copy of catalog.FieldDefinitionRecord (see repo.go's doc comment
// for why orders owns this query rather than depending on catalog.Service).
type FieldDefinitionRecord struct {
	ID         int64
	CategoryID int64
	Code       string
	Label      string
	Type       string
}

// DictionaryValueRecord mirrors a dictionary_values row, reduced to just the
// display text a snapshot needs. Unlike catalog.DictionaryValueRecord, there
// is no IsArchived here: attributes_snapshot freezes plain text forever, so
// a later archival of the dictionary value can never change what a past
// order already shows (docs/architecture.md's order_items invariant) — this
// package has no reason to know or care whether a value is archived.
type DictionaryValueRecord struct {
	ID    int64
	Value string
}

// PaymentMethodRecord mirrors an active payment_methods row, as needed to
// freeze payment_name_snapshot at checkout time.
type PaymentMethodRecord struct {
	ID       int64
	Code     string
	Name     string
	Provider string
	IsActive bool
}

// InsertOrderParams is Store.InsertOrder's input: everything the orders row
// needs, already resolved and priced by Service.
type InsertOrderParams struct {
	UserID                int64
	DeliveryMethodID      int64
	PaymentMethodID       int64
	Total                 string // Money
	DeliveryNameSnapshot  string
	DeliveryPriceSnapshot string // Money
	PaymentNameSnapshot   string
	Address               AddressSnapshot
}

// InsertOrderItemParams is Store.InsertOrderItem's input: one already-
// snapshotted line.
type InsertOrderItemParams struct {
	ProductID  int64
	Name       string
	Price      string // Money
	Quantity   int
	Attributes []openapi.AttributeSnapshot
}

// OrderHeader is the just-inserted orders row's RETURNING columns, before
// items are attached.
type OrderHeader struct {
	ID        int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

// AddressSnapshot is the delivery_address JSONB shape this package writes
// and reads: the contract's Address fields (docs/api/openapi.yaml) plus one
// extra judgment-call key, OrderComment. The contract's top-level
// `Order.comment` ("a free-text delivery note from the customer") has no
// column of its own in docs/database.md's `orders` table, and that schema's
// own doc comment on the field flags the resolution: "if adopted, it likely
// belongs inside delivery_address jsonb rather than a new column, to avoid a
// migration." This struct is that resolution — encoding/json flattens the
// embedded openapi.Address's fields alongside order_comment when this type
// is marshaled, and recovers both on unmarshal (see dto.go).
type AddressSnapshot struct {
	openapi.Address
	OrderComment *string `json:"order_comment,omitempty"`
}

// OrderItemRecord mirrors an order_items row, with Attributes already
// decoded from JSONB into the wire shape directly — no re-resolution
// against field_definitions/dictionary_values happens on read; the snapshot
// is exactly what CreateOrder froze at purchase time (see dto.go).
type OrderItemRecord struct {
	ID         int64
	ProductID  *int64
	Name       string
	Price      string // Money
	Quantity   int
	Attributes []openapi.AttributeSnapshot
}

// OrderRecord mirrors an orders row plus its items, as needed to build the
// full openapi.Order wire response (see dto.go's orderToWire).
type OrderRecord struct {
	ID                    int64
	UserID                int64
	DeliveryMethodID      *int64
	PaymentMethodID       *int64
	Status                string
	Total                 string // Money
	DeliveryNameSnapshot  string
	DeliveryPriceSnapshot string // Money
	PaymentNameSnapshot   string
	Address               AddressSnapshot
	Items                 []OrderItemRecord
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// Filter parametrizes Store.ListOrdersByCustomer (GET /orders).
type Filter struct {
	// Status, when non-empty, restricts to these OrderStatus values (OR'd
	// together) — the contract's repeatable `status` query parameter.
	Status       []string
	CreatedAtGTE *time.Time
	CreatedAtLTE *time.Time
	Page         int
	Limit        int
	// SortField is "created_at" (default) or "total"; the contract documents
	// no other allowed field and no 400 for an unrecognized one, so an
	// unrecognized `sort` token is silently ignored in favor of the default
	// (matching content.ListPosts' leniency, not catalog.ListProducts'
	// strictness).
	SortField string
	SortDesc  bool
}
