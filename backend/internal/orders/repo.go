package orders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// ErrNotFound covers every "no such row" lookup this package does: an order
// (GetOrderByID), a locked product that no longer exists at all
// (LockProductForUpdate — Service.CreateOrder folds this into
// ErrInsufficientStock, see service.go), or a payment method that doesn't
// exist or isn't active (GetActivePaymentMethod — collapsing "missing" and
// "inactive" the same way cart.ErrProductNotFound does).
var ErrNotFound = errors.New("orders: not found")

// ErrInsufficientStock is CreateOrder's documented 409 for "cart empty, or
// stock is insufficient for one or more lines" — a locked line whose product
// is missing, inactive, or has stock < the requested quantity.
var ErrInsufficientStock = errors.New("orders: insufficient stock or inactive product")

// Tx is an opaque, package-scoped transaction handle: Store.Begin returns
// one, and every Store method that must run inside the same checkout
// transaction takes it. Lock ordering and the multi-step assemble/validate/
// write sequence (cart -> lock+decrement -> delivery quote -> insert) is
// business logic, so it is driven by Service, not hidden inside a single
// opaque Repo method the way internal/auth.Repo.RotateRefreshToken drives
// its own (much simpler) transaction. Defining this narrow interface —
// rather than exposing pgx.Tx directly on Store — is what lets fakeStore
// back Service's unit tests (service_test.go) without a real Postgres
// connection or a fake pgx.Tx implementation (see fake_store_test.go's own
// doc comment). *pgx.Tx already satisfies this by construction (Repo.Begin
// below returns one), so Repo needs no adapter type.
type Tx interface {
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// Store is the persistence contract Service depends on. *Repo is the
// production implementation backed by pgx; tests substitute an in-memory
// fake (fake_store_test.go) so business-logic coverage (lock ordering,
// stock-insufficient/empty-cart 409s, attribute-snapshot resolution,
// rollback-on-failure) doesn't require a live database. The SQL in *Repo's
// methods is exercised for real separately (repo_integration_test.go),
// following internal/auth's pattern — importantly, the actual FOR UPDATE
// row locking, which a fake cannot validate.
type Store interface {
	Begin(ctx context.Context) (Tx, error)

	LockProductForUpdate(ctx context.Context, tx Tx, productID int64) (*ProductLockRecord, error)
	DecrementStock(ctx context.Context, tx Tx, productID int64, qty int) error

	ListFieldDefinitionsByCategoryIDs(ctx context.Context, tx Tx, categoryIDs []int64) ([]FieldDefinitionRecord, error)
	ListDictionaryValuesByIDs(ctx context.Context, tx Tx, ids []int64) (map[int64]DictionaryValueRecord, error)

	GetActivePaymentMethod(ctx context.Context, tx Tx, id int64) (*PaymentMethodRecord, error)

	InsertOrder(ctx context.Context, tx Tx, p InsertOrderParams) (*OrderHeader, error)
	InsertOrderItem(ctx context.Context, tx Tx, orderID int64, item InsertOrderItemParams) (int64, error)
	// InsertOutboxEvent writes exactly one outbox row inside tx and stamps
	// its own id back into payload as "outbox_id" — see the two-statement
	// implementation below. eventType/payload must match the fixed contract
	// the worker/notifications agent's consumer depends on (see
	// service.go's CreateOrder for the exact payload shape).
	InsertOutboxEvent(ctx context.Context, tx Tx, eventType string, payload map[string]any) (int64, error)

	GetOrderByID(ctx context.Context, id int64) (*OrderRecord, error)
	ListOrdersByCustomer(ctx context.Context, customerID int64, f Filter) ([]OrderRecord, int, error)
}

// Repo is the pgx-backed persistence for the Orders Module. Per ADR-005/the
// project's no-ORM rule, it is hand-written SQL over pgxpool — no query
// builder, no generated repository.
//
// It duplicates two small catalog queries (field_definitions,
// dictionary_values) rather than depending on catalog.Service — the same
// judgment call cart.Repo documents for its own product-snapshot query:
// routing through catalog would pull in that package's read-through cache
// and full facet-resolution machinery, neither of which checkout needs, and
// this package's own attribute resolution produces a genuinely different
// shape (frozen plain text, not a live dictionary-value id) anyway — see
// dto.go's buildAttributeSnapshots.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo builds a Repo over an already-connected pool (api owns the pool's
// lifecycle; see cmd/api/main.go).
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

var _ Store = (*Repo)(nil)

// Begin starts the checkout transaction Service.CreateOrder drives.
func (r *Repo) Begin(ctx context.Context) (Tx, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin checkout transaction: %w", err)
	}
	return tx, nil
}

// pgxTx type-asserts tx (Store's opaque Tx) back to a real pgx.Tx so this
// Repo's methods can run SQL against it. Only Repo.Begin ever produces a
// value satisfying this — see Tx's own doc comment for why fakeStore doesn't
// need to.
func pgxTx(tx Tx) (pgx.Tx, error) {
	t, ok := tx.(pgx.Tx)
	if !ok {
		return nil, fmt.Errorf("orders: tx is not a pgx.Tx (got %T) — every Tx passed to a transactional Repo method must come from Repo.Begin", tx)
	}
	return t, nil
}

// LockProductForUpdate reads and row-locks one products row inside tx.
// Service.CreateOrder is responsible for calling this once per line, in
// ascending product_id order, so two concurrent checkouts sharing
// overlapping products can never acquire these locks in opposite orders (the
// classic lock-ordering deadlock) — see service.go's doc comment on that
// loop for the full reasoning.
func (r *Repo) LockProductForUpdate(ctx context.Context, tx Tx, productID int64) (*ProductLockRecord, error) {
	pgxT, err := pgxTx(tx)
	if err != nil {
		return nil, err
	}

	var p ProductLockRecord
	var attrsRaw []byte
	err = pgxT.QueryRow(ctx, `
		SELECT id, category_id, name, price::text, stock, is_active, attributes
		FROM products
		WHERE id = $1
		FOR UPDATE
	`, productID).Scan(&p.ID, &p.CategoryID, &p.Name, &p.Price, &p.Stock, &p.IsActive, &attrsRaw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("lock product %d: %w", productID, err)
	}
	if len(attrsRaw) > 0 {
		if err := json.Unmarshal(attrsRaw, &p.Attributes); err != nil {
			return nil, fmt.Errorf("decode attributes for product %d: %w", productID, err)
		}
	}
	return &p, nil
}

// DecrementStock applies the checkout decrement. No additional locking is
// needed here — the row is already held by this transaction's earlier
// LockProductForUpdate call.
func (r *Repo) DecrementStock(ctx context.Context, tx Tx, productID int64, qty int) error {
	pgxT, err := pgxTx(tx)
	if err != nil {
		return err
	}
	if _, err := pgxT.Exec(ctx, `UPDATE products SET stock = stock - $1 WHERE id = $2`, qty, productID); err != nil {
		return fmt.Errorf("decrement stock for product %d: %w", productID, err)
	}
	return nil
}

// ListFieldDefinitionsByCategoryIDs batch-fetches every field definition for
// every category in categoryIDs in one query — Service.CreateOrder collects
// the distinct categories of every purchased line first specifically so this
// is one call, never one query per line.
func (r *Repo) ListFieldDefinitionsByCategoryIDs(ctx context.Context, tx Tx, categoryIDs []int64) ([]FieldDefinitionRecord, error) {
	if len(categoryIDs) == 0 {
		return nil, nil
	}
	pgxT, err := pgxTx(tx)
	if err != nil {
		return nil, err
	}

	rows, err := pgxT.Query(ctx, `
		SELECT id, category_id, code, label, type
		FROM field_definitions
		WHERE category_id = ANY($1)
	`, categoryIDs)
	if err != nil {
		return nil, fmt.Errorf("list field definitions: %w", err)
	}
	defer rows.Close()

	var out []FieldDefinitionRecord
	for rows.Next() {
		var fd FieldDefinitionRecord
		if err := rows.Scan(&fd.ID, &fd.CategoryID, &fd.Code, &fd.Label, &fd.Type); err != nil {
			return nil, fmt.Errorf("scan field definition: %w", err)
		}
		out = append(out, fd)
	}
	return out, rows.Err()
}

// ListDictionaryValuesByIDs batch-resolves dictionary value ids to display
// text. Archived values ARE included (no archived_at filter) — a purchased
// line's attributes_snapshot must still resolve correctly even if the
// dictionary value backing it was archived between the last catalog read and
// this checkout, matching catalog.Repo.ListDictionaryValuesByIDs' identical
// "include archived" discipline.
func (r *Repo) ListDictionaryValuesByIDs(ctx context.Context, tx Tx, ids []int64) (map[int64]DictionaryValueRecord, error) {
	out := map[int64]DictionaryValueRecord{}
	if len(ids) == 0 {
		return out, nil
	}
	pgxT, err := pgxTx(tx)
	if err != nil {
		return nil, err
	}

	rows, err := pgxT.Query(ctx, `SELECT id, value FROM dictionary_values WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("list dictionary values: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var d DictionaryValueRecord
		if err := rows.Scan(&d.ID, &d.Value); err != nil {
			return nil, fmt.Errorf("scan dictionary value: %w", err)
		}
		out[d.ID] = d
	}
	return out, rows.Err()
}

// GetActivePaymentMethod looks up a payment_methods row for freezing
// payment_name_snapshot. See ErrNotFound's doc comment for why "missing" and
// "inactive" collapse into one error here.
func (r *Repo) GetActivePaymentMethod(ctx context.Context, tx Tx, id int64) (*PaymentMethodRecord, error) {
	pgxT, err := pgxTx(tx)
	if err != nil {
		return nil, err
	}

	var pm PaymentMethodRecord
	err = pgxT.QueryRow(ctx, `
		SELECT id, code, name, provider, is_active FROM payment_methods WHERE id = $1
	`, id).Scan(&pm.ID, &pm.Code, &pm.Name, &pm.Provider, &pm.IsActive)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get payment method %d: %w", id, err)
	}
	if !pm.IsActive {
		return nil, ErrNotFound
	}
	return &pm, nil
}

// InsertOrder inserts the orders row. status is always 'pending_payment'
// (see this package's doc comment) — never taken from the caller.
func (r *Repo) InsertOrder(ctx context.Context, tx Tx, p InsertOrderParams) (*OrderHeader, error) {
	pgxT, err := pgxTx(tx)
	if err != nil {
		return nil, err
	}

	addrJSON, err := json.Marshal(p.Address)
	if err != nil {
		return nil, fmt.Errorf("encode delivery address: %w", err)
	}

	var h OrderHeader
	err = pgxT.QueryRow(ctx, `
		INSERT INTO orders (
			user_id, delivery_method_id, payment_method_id, status, total,
			delivery_name_snapshot, delivery_price_snapshot, payment_name_snapshot, delivery_address
		) VALUES ($1, $2, $3, 'pending_payment', $4, $5, $6, $7, $8)
		RETURNING id, created_at, updated_at
	`, p.UserID, p.DeliveryMethodID, p.PaymentMethodID, p.Total,
		p.DeliveryNameSnapshot, p.DeliveryPriceSnapshot, p.PaymentNameSnapshot, addrJSON,
	).Scan(&h.ID, &h.CreatedAt, &h.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("insert order: %w", err)
	}
	return &h, nil
}

// InsertOrderItem inserts one order_items row, freezing Attributes as JSONB
// exactly as computed by dto.go's buildAttributeSnapshots — never
// re-resolved on read.
func (r *Repo) InsertOrderItem(ctx context.Context, tx Tx, orderID int64, item InsertOrderItemParams) (int64, error) {
	pgxT, err := pgxTx(tx)
	if err != nil {
		return 0, err
	}

	attrs := item.Attributes
	if attrs == nil {
		attrs = []openapi.AttributeSnapshot{}
	}
	attrsJSON, err := json.Marshal(attrs)
	if err != nil {
		return 0, fmt.Errorf("encode attributes snapshot: %w", err)
	}

	var id int64
	err = pgxT.QueryRow(ctx, `
		INSERT INTO order_items (order_id, product_id, name_snapshot, price_snapshot, qty, attributes_snapshot)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id
	`, orderID, item.ProductID, item.Name, item.Price, item.Quantity, attrsJSON).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("insert order item: %w", err)
	}
	return id, nil
}

// InsertOutboxEvent writes one outbox row and stamps outbox_id = id back
// into its own payload, per issue #8's fixed contract with the
// worker/notifications agent: the row committed to outbox.payload must
// contain outbox_id equal to its own outbox.id. Two statements (INSERT then
// UPDATE), both inside the same checkout transaction tx — the row is
// invisible to the relay until that transaction commits either way, so this
// is still atomic with the rest of checkout.
func (r *Repo) InsertOutboxEvent(ctx context.Context, tx Tx, eventType string, payload map[string]any) (int64, error) {
	pgxT, err := pgxTx(tx)
	if err != nil {
		return 0, err
	}

	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("encode outbox payload: %w", err)
	}

	var id int64
	if err := pgxT.QueryRow(ctx, `
		INSERT INTO outbox (event_type, payload) VALUES ($1, $2) RETURNING id
	`, eventType, payloadJSON).Scan(&id); err != nil {
		return 0, fmt.Errorf("insert outbox event: %w", err)
	}

	if _, err := pgxT.Exec(ctx, `
		UPDATE outbox SET payload = payload || jsonb_build_object('outbox_id', $1::bigint) WHERE id = $1
	`, id); err != nil {
		return 0, fmt.Errorf("stamp outbox_id: %w", err)
	}
	return id, nil
}

const orderSelectCols = `
	o.id, o.user_id, o.delivery_method_id, o.payment_method_id, o.status, o.total::text,
	o.delivery_name_snapshot, o.delivery_price_snapshot::text, o.payment_name_snapshot,
	o.delivery_address, o.created_at, o.updated_at
`

func scanOrder(row pgx.Row) (*OrderRecord, error) {
	var o OrderRecord
	var addrRaw []byte
	if err := row.Scan(
		&o.ID, &o.UserID, &o.DeliveryMethodID, &o.PaymentMethodID, &o.Status, &o.Total,
		&o.DeliveryNameSnapshot, &o.DeliveryPriceSnapshot, &o.PaymentNameSnapshot,
		&addrRaw, &o.CreatedAt, &o.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan order: %w", err)
	}
	if len(addrRaw) > 0 {
		if err := json.Unmarshal(addrRaw, &o.Address); err != nil {
			return nil, fmt.Errorf("decode delivery address: %w", err)
		}
	}
	return &o, nil
}

// GetOrderByID reads one order plus its items (two queries total, never
// N+1 — the second is a single WHERE order_id = ANY($1) call).
func (r *Repo) GetOrderByID(ctx context.Context, id int64) (*OrderRecord, error) {
	row := r.pool.QueryRow(ctx, `SELECT `+orderSelectCols+` FROM orders o WHERE o.id = $1`, id)
	order, err := scanOrder(row)
	if err != nil {
		return nil, err
	}

	itemsByOrder, err := r.listOrderItemsByOrderIDs(ctx, []int64{id})
	if err != nil {
		return nil, err
	}
	order.Items = itemsByOrder[id]
	return order, nil
}

// listOrderItemsByOrderIDs batch-fetches every line for every order in
// orderIDs in one query, grouped by order_id — ListOrdersByCustomer and
// GetOrderByID both use this so neither ever issues one order_items query
// per order.
func (r *Repo) listOrderItemsByOrderIDs(ctx context.Context, orderIDs []int64) (map[int64][]OrderItemRecord, error) {
	out := map[int64][]OrderItemRecord{}
	if len(orderIDs) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT order_id, id, product_id, name_snapshot, price_snapshot::text, qty, attributes_snapshot
		FROM order_items
		WHERE order_id = ANY($1)
		ORDER BY order_id, id
	`, orderIDs)
	if err != nil {
		return nil, fmt.Errorf("list order items: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var orderID int64
		var it OrderItemRecord
		var attrsRaw []byte
		if err := rows.Scan(&orderID, &it.ID, &it.ProductID, &it.Name, &it.Price, &it.Quantity, &attrsRaw); err != nil {
			return nil, fmt.Errorf("scan order item: %w", err)
		}
		if len(attrsRaw) > 0 {
			if err := json.Unmarshal(attrsRaw, &it.Attributes); err != nil {
				return nil, fmt.Errorf("decode attributes snapshot: %w", err)
			}
		}
		out[orderID] = append(out[orderID], it)
	}
	return out, rows.Err()
}

// ListOrdersByCustomer returns customerID's orders matching f, plus the
// total count (ignoring Page/Limit) for pagination meta.
func (r *Repo) ListOrdersByCustomer(ctx context.Context, customerID int64, f Filter) ([]OrderRecord, int, error) {
	conds := []string{"o.user_id = $1"}
	args := []any{customerID}

	if len(f.Status) > 0 {
		args = append(args, f.Status)
		conds = append(conds, fmt.Sprintf("o.status = ANY($%d)", len(args)))
	}
	if f.CreatedAtGTE != nil {
		args = append(args, *f.CreatedAtGTE)
		conds = append(conds, fmt.Sprintf("o.created_at >= $%d", len(args)))
	}
	if f.CreatedAtLTE != nil {
		args = append(args, *f.CreatedAtLTE)
		conds = append(conds, fmt.Sprintf("o.created_at <= $%d", len(args)))
	}
	whereSQL := strings.Join(conds, " AND ")

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders o WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count orders: %w", err)
	}

	orderCol := "o.created_at"
	if f.SortField == "total" {
		orderCol = "o.total"
	}
	dir := "ASC"
	if f.SortDesc {
		dir = "DESC"
	}

	selectArgs := append(append([]any{}, args...), f.Limit, httpx.Offset(f.Page, f.Limit))
	query := fmt.Sprintf(`
		SELECT %s
		FROM orders o
		WHERE %s
		ORDER BY %s %s, o.id
		LIMIT $%d OFFSET $%d
	`, orderSelectCols, whereSQL, orderCol, dir, len(selectArgs)-1, len(selectArgs))

	rows, err := r.pool.Query(ctx, query, selectArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list orders: %w", err)
	}
	defer rows.Close()

	orders := []OrderRecord{}
	ids := make([]int64, 0)
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, 0, err
		}
		orders = append(orders, *o)
		ids = append(ids, o.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list orders: %w", err)
	}

	itemsByOrder, err := r.listOrderItemsByOrderIDs(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	for i := range orders {
		orders[i].Items = itemsByOrder[orders[i].ID]
	}
	return orders, total, nil
}
