package orders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/prog-time/tg-shop/backend/internal/auth"
	"github.com/prog-time/tg-shop/backend/internal/delivery"
	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// ErrCartEmpty is createOrder's documented 409 when the customer's cart has
// no lines to check out.
var ErrCartEmpty = errors.New("orders: cart is empty")

// ErrForbidden is getMyOrder's documented 403: the order exists but belongs
// to a different customer (an IDOR check, not a 404 — the contract
// distinguishes the two, docs/api/openapi.yaml GetMyOrder responses).
var ErrForbidden = errors.New("orders: order does not belong to this customer")

// ValidationError signals a caller-supplied field failed contract
// validation, matching cart.ValidationError's discipline (Handlers map this
// to the unified 422 VALIDATION_ERROR envelope).
type ValidationError struct {
	Field string
	Issue string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Issue) }

// CartStore is the minimal capability Service.CreateOrder needs from the
// Cart Module: the raw line items to check out, and clearing them once the
// order commits. *cart.Service satisfies this — see cart.Service.RawItems'
// own doc comment for why checkout needs that raw shape, not cart's
// re-priced openapi.Cart read DTO.
type CartStore interface {
	RawItems(ctx context.Context, customerID int64) (map[int64]int, error)
	ClearCart(ctx context.Context, customerID int64) error
}

// CustomerStore resolves the storefront customer identity (users.id +
// telegram_id). *auth.Repo already does exactly this for GET /me
// (UpsertCustomerByTelegramID) — reused here rather than a parallel upsert;
// auth has no dependency on orders, so this creates no import cycle. A
// customer row existing before checkout starts is harmless even if the rest
// of checkout later fails and rolls back, so this call happens outside the
// checkout transaction.
type CustomerStore interface {
	UpsertCustomerByTelegramID(ctx context.Context, u auth.TelegramUser) (*auth.CustomerRecord, error)
}

// DeliveryQuoter is the minimal capability Service.CreateOrder needs from
// the Delivery Module: computing a real, config-applied quote for the
// order's actual (stock-locked) subtotal. *delivery.Service satisfies this —
// the same Quote method POST /delivery-quotes calls for its own
// non-persisting preview (see that package's doc comment).
type DeliveryQuoter interface {
	Quote(ctx context.Context, deliveryMethodID int64, cartSubtotal string) (*delivery.Quote, error)
}

// Service implements the Orders Module's business logic: checkout (a single
// Postgres transaction: lock+decrement stock -> delivery quote -> order+
// items+outbox) and reading back the authenticated customer's own orders.
// HTTP decoding/encoding lives in handlers.go; Service never touches
// net/http.
type Service struct {
	Repo      Store
	Cart      CartStore
	Customers CustomerStore
	Delivery  DeliveryQuoter
}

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

// CreateOrder implements POST /orders: the checkout transaction described in
// docs/architecture.md's Orders Module rule and Dynamic View sequence
// diagram — assemble the cart, lock+decrement stock, quote delivery,
// snapshot everything onto the order, write the outbox event, commit, then
// (only on success) clear the cart.
func (s *Service) CreateOrder(ctx context.Context, tgUser auth.TelegramUser, req openapi.CreateOrderRequest) (*openapi.Order, error) {
	if req.DeliveryMethodId < 1 {
		return nil, &ValidationError{Field: "delivery_method_id", Issue: "must be a positive integer"}
	}
	if req.PaymentMethodId < 1 {
		return nil, &ValidationError{Field: "payment_method_id", Issue: "must be a positive integer"}
	}
	if ve := validateAddress(req.Address); ve != nil {
		return nil, ve
	}

	// Harmless outside the transaction: a customer row existing before
	// checkout starts is fine even if everything below rolls back.
	cust, err := s.Customers.UpsertCustomerByTelegramID(ctx, tgUser)
	if err != nil {
		return nil, fmt.Errorf("resolve customer: %w", err)
	}

	rawItems, err := s.Cart.RawItems(ctx, tgUser.ID)
	if err != nil {
		return nil, fmt.Errorf("load cart: %w", err)
	}
	if len(rawItems) == 0 {
		return nil, ErrCartEmpty
	}

	// Deadlock-safe lock ordering (db-agent stage's flagged risk): sort
	// product_ids ascending before looping SELECT ... FOR UPDATE, so two
	// concurrent checkouts sharing overlapping products can never acquire
	// these row locks in opposite orders — the classic ordering deadlock.
	ids := make([]int64, 0, len(rawItems))
	for id := range rawItems {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	tx, err := s.Repo.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin checkout transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	lines := make([]ProductLockRecord, 0, len(ids))
	categorySet := map[int64]struct{}{}
	for _, id := range ids {
		qty := rawItems[id]
		p, err := s.Repo.LockProductForUpdate(ctx, tx, id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, ErrInsufficientStock
			}
			return nil, fmt.Errorf("lock product %d: %w", id, err)
		}
		if !p.IsActive || p.Stock < qty {
			return nil, ErrInsufficientStock
		}
		if err := s.Repo.DecrementStock(ctx, tx, id, qty); err != nil {
			return nil, fmt.Errorf("decrement stock for product %d: %w", id, err)
		}
		lines = append(lines, *p)
		categorySet[p.CategoryID] = struct{}{}
	}

	categoryIDs := make([]int64, 0, len(categorySet))
	for id := range categorySet {
		categoryIDs = append(categoryIDs, id)
	}
	fieldDefs, err := s.Repo.ListFieldDefinitionsByCategoryIDs(ctx, tx, categoryIDs)
	if err != nil {
		return nil, fmt.Errorf("load field definitions: %w", err)
	}
	fieldDefsByCategory := map[int64][]FieldDefinitionRecord{}
	for _, fd := range fieldDefs {
		fieldDefsByCategory[fd.CategoryID] = append(fieldDefsByCategory[fd.CategoryID], fd)
	}

	// Collect every dictionary_value_id referenced by any purchased line's
	// attributes so dictionary/dictionary_multi fields resolve to display
	// text in one batch query below — never one query per line.
	dictIDSet := map[int64]struct{}{}
	for _, line := range lines {
		for _, fd := range fieldDefsByCategory[line.CategoryID] {
			if fd.Type != string(openapi.FieldDefinitionTypeDictionary) && fd.Type != string(openapi.FieldDefinitionTypeDictionaryMulti) {
				continue
			}
			raw, ok := line.Attributes[strconv.FormatInt(fd.ID, 10)]
			if !ok {
				continue
			}
			var valueIDs []int64
			if err := json.Unmarshal(raw, &valueIDs); err != nil {
				return nil, fmt.Errorf("decode dictionary_value_ids (field_definition_id=%d): %w", fd.ID, err)
			}
			for _, vid := range valueIDs {
				dictIDSet[vid] = struct{}{}
			}
		}
	}
	dictIDs := make([]int64, 0, len(dictIDSet))
	for id := range dictIDSet {
		dictIDs = append(dictIDs, id)
	}
	dictByID, err := s.Repo.ListDictionaryValuesByIDs(ctx, tx, dictIDs)
	if err != nil {
		return nil, fmt.Errorf("load dictionary values: %w", err)
	}

	var subtotalCents int64
	itemParams := make([]InsertOrderItemParams, 0, len(lines))
	for _, line := range lines {
		qty := rawItems[line.ID]
		priceCents, err := moneyToCents(line.Price)
		if err != nil {
			return nil, fmt.Errorf("parse product price: %w", err)
		}
		subtotalCents += priceCents * int64(qty)

		snapshots, err := buildAttributeSnapshots(line.Attributes, fieldDefsByCategory[line.CategoryID], dictByID)
		if err != nil {
			return nil, fmt.Errorf("resolve attribute snapshot for product %d: %w", line.ID, err)
		}
		itemParams = append(itemParams, InsertOrderItemParams{
			ProductID:  line.ID,
			Name:       line.Name,
			Price:      line.Price,
			Quantity:   qty,
			Attributes: snapshots,
		})
	}

	pm, err := s.Repo.GetActivePaymentMethod(ctx, tx, req.PaymentMethodId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("load payment method: %w", err)
	}

	// Judgment call: the delivery quote is computed against `delivery_methods`
	// via Delivery.Quote, which reads through its own pool rather than tx —
	// delivery_methods is never mutated by checkout, so reading it outside
	// this write transaction doesn't compromise the atomicity of the writes
	// below (stock decrement + order + items + outbox either all commit or
	// all roll back together regardless).
	quote, err := s.Delivery.Quote(ctx, req.DeliveryMethodId, centsToMoney(subtotalCents))
	if err != nil {
		if errors.Is(err, delivery.ErrNotFound) {
			return nil, delivery.ErrNotFound
		}
		return nil, fmt.Errorf("quote delivery: %w", err)
	}
	deliveryCents, err := moneyToCents(quote.Cost)
	if err != nil {
		return nil, fmt.Errorf("parse delivery cost: %w", err)
	}
	totalCents := subtotalCents + deliveryCents

	addr := AddressSnapshot{Address: req.Address, OrderComment: req.Comment}

	header, err := s.Repo.InsertOrder(ctx, tx, InsertOrderParams{
		UserID:                cust.ID,
		DeliveryMethodID:      req.DeliveryMethodId,
		PaymentMethodID:       req.PaymentMethodId,
		Total:                 centsToMoney(totalCents),
		DeliveryNameSnapshot:  quote.Name,
		DeliveryPriceSnapshot: quote.Cost,
		PaymentNameSnapshot:   pm.Name,
		Address:               addr,
	})
	if err != nil {
		return nil, fmt.Errorf("insert order: %w", err)
	}

	items := make([]OrderItemRecord, 0, len(itemParams))
	for _, ip := range itemParams {
		itemID, err := s.Repo.InsertOrderItem(ctx, tx, header.ID, ip)
		if err != nil {
			return nil, fmt.Errorf("insert order item: %w", err)
		}
		pid := ip.ProductID
		items = append(items, OrderItemRecord{
			ID: itemID, ProductID: &pid, Name: ip.Name, Price: ip.Price, Quantity: ip.Quantity, Attributes: ip.Attributes,
		})
	}

	// The fixed outbox event contract shared with the worker/notifications
	// agent's half of issue #8 — field set, names and types below MUST match
	// exactly; do not add or omit a field. outbox_id is stamped onto the row
	// by InsertOutboxEvent itself (see repo.go).
	outboxPayload := map[string]any{
		"order_id":      header.ID,
		"order_number":  OrderNumber(header.ID),
		"telegram_id":   cust.TelegramID,
		"total":         centsToMoney(totalCents),
		"delivery_name": quote.Name,
		"created_at":    header.CreatedAt.UTC().Format(time.RFC3339),
	}
	if _, err := s.Repo.InsertOutboxEvent(ctx, tx, "order.created", outboxPayload); err != nil {
		return nil, fmt.Errorf("write outbox event: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit checkout transaction: %w", err)
	}
	committed = true

	// Cart is cleared only after a successful commit — never before, and
	// never on rollback. The order is already durably committed at this
	// point, so a failure here must not turn into a failed checkout
	// response: best-effort, matching content.Service.cacheSet's identical
	// "a non-critical follow-up write must not fail the request" discipline.
	_ = s.Cart.ClearCart(ctx, tgUser.ID)

	rec := OrderRecord{
		ID:                    header.ID,
		UserID:                cust.ID,
		DeliveryMethodID:      &req.DeliveryMethodId,
		PaymentMethodID:       &req.PaymentMethodId,
		Status:                "pending_payment",
		Total:                 centsToMoney(totalCents),
		DeliveryNameSnapshot:  quote.Name,
		DeliveryPriceSnapshot: quote.Cost,
		PaymentNameSnapshot:   pm.Name,
		Address:               addr,
		Items:                 items,
		CreatedAt:             header.CreatedAt,
		UpdatedAt:             header.UpdatedAt,
	}
	return orderToWire(rec)
}

// ListResult is ListMyOrders' return shape: the wire items plus pagination
// meta.
type ListResult struct {
	Items []openapi.Order
	Meta  openapi.PaginationMeta
}

// ListMyOrders implements GET /orders.
func (s *Service) ListMyOrders(ctx context.Context, tgUser auth.TelegramUser, params openapi.ListMyOrdersParams) (*ListResult, error) {
	cust, err := s.Customers.UpsertCustomerByTelegramID(ctx, tgUser)
	if err != nil {
		return nil, fmt.Errorf("resolve customer: %w", err)
	}

	f := Filter{
		Page:         httpx.NormalizePage(params.Page),
		Limit:        httpx.NormalizeLimit(params.Limit),
		CreatedAtGTE: params.CreatedAtGte,
		CreatedAtLTE: params.CreatedAtLte,
		SortField:    "created_at",
		SortDesc:     true,
	}
	if params.Status != nil {
		for _, st := range *params.Status {
			f.Status = append(f.Status, string(st))
		}
	}
	if params.Sort != nil {
		for _, tok := range strings.Split(*params.Sort, ",") {
			tok = strings.TrimSpace(tok)
			desc := false
			if strings.HasPrefix(tok, "-") {
				desc = true
				tok = tok[1:]
			}
			if tok == "created_at" || tok == "total" {
				f.SortField = tok
				f.SortDesc = desc
				break
			}
		}
	}

	records, total, err := s.Repo.ListOrdersByCustomer(ctx, cust.ID, f)
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}

	items := make([]openapi.Order, 0, len(records))
	for _, rec := range records {
		wire, err := orderToWire(rec)
		if err != nil {
			return nil, fmt.Errorf("build order response: %w", err)
		}
		items = append(items, *wire)
	}

	return &ListResult{
		Items: items,
		Meta:  openapi.PaginationMeta{Page: f.Page, Limit: f.Limit, Total: total, TotalPages: httpx.TotalPages(total, f.Limit)},
	}, nil
}

// GetMyOrder implements GET /orders/{orderId}, including the IDOR check the
// contract documents as a 403 (docs/api/openapi.yaml GetMyOrder), not a bare
// 404 — a customer must learn that an order id exists but isn't theirs
// separately from "no such order at all".
func (s *Service) GetMyOrder(ctx context.Context, tgUser auth.TelegramUser, orderID int64) (*openapi.Order, error) {
	cust, err := s.Customers.UpsertCustomerByTelegramID(ctx, tgUser)
	if err != nil {
		return nil, fmt.Errorf("resolve customer: %w", err)
	}

	rec, err := s.Repo.GetOrderByID(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if rec.UserID != cust.ID {
		return nil, ErrForbidden
	}
	return orderToWire(*rec)
}
