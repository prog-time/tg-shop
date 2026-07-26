package cart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/prog-time/tg-shop/backend/internal/media"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// DefaultTTL is the cart's sliding Redis TTL, refreshed on every mutation
// (add/update/remove/clear) but deliberately NOT on a bare read — see
// saveRecord and GetCart below. Same judgment-call discipline as
// internal/auth/refresh_token.go's 30-day RefreshTokenTTL and
// internal/catalog/service.go's DefaultCacheTTL: the issue left this open,
// so it is fixed here with the reasoning on record rather than left as a
// `❓`. 30 days is long enough that "переживает переоткрытие" (issue #7's own
// acceptance criterion — the cart must survive the customer closing and
// reopening the Telegram Web App, realistically days apart for ordinary
// shopping behavior) holds in practice, and short enough that a cart
// abandoned for good doesn't accumulate in Redis forever.
const DefaultTTL = 30 * 24 * time.Hour

var (
	// ErrProductNotFound covers both "no such product id" and "product
	// exists but is_active = false" — addCartItem/updateCartItem's contract
	// doesn't distinguish the two; both map to the documented 404.
	ErrProductNotFound = errors.New("cart: product not found or inactive")
	// ErrLineNotFound is updateCartItem/removeCartItem's 404 when productId
	// isn't currently a line in this customer's cart.
	ErrLineNotFound = errors.New("cart: no such line in cart")
	// ErrInsufficientStock is addCartItem/updateCartItem's documented 409:
	// the resulting quantity would exceed the product's current stock.
	ErrInsufficientStock = errors.New("cart: requested quantity exceeds available stock")
)

// ValidationError signals a caller-supplied field failed contract validation
// (quantity < 1, a non-positive product_id). Handlers translate this into
// the unified 422 VALIDATION_ERROR envelope, matching internal/auth's
// AdminLogin/AdminRefresh field-validation style.
type ValidationError struct {
	Field string
	Issue string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Issue) }

// record is the Redis-stored shape of one customer's cart: a single JSON
// blob under key "cart:{customerID}" — not a Redis hash. A hash would allow
// an atomic HINCRBY for the additive addCartItem case, but every operation
// this contract defines (including the plain GET) reads or writes the
// *whole* cart at once — there is no "get one line" endpoint — and the
// stock ceiling still needs a read-modify-write regardless (HINCRBY alone
// can't enforce "don't exceed stock" atomically either). A single JSON
// value is simpler to reason about and matches that whole-cart access
// pattern exactly; this is the tradeoff issue #7 asked to be documented
// rather than left implicit.
type record struct {
	// Items maps a product_id (decimal string — JSON object keys are always
	// strings) to its stored quantity. Prices/names/images are never stored
	// here: the contract requires live catalog data on every read (see
	// buildWire), so persisting them here would either drift stale or be
	// dead weight recomputed anyway.
	Items     map[string]int `json:"items"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// Service implements the Cart Module's business logic: Redis-backed line
// storage plus live re-pricing/re-validation against the catalog on every
// read and mutation. HTTP decoding/encoding lives in handlers.go; Service
// never touches net/http.
type Service struct {
	// Redis is the cart's sole system of record — never PostgreSQL, per
	// docs/architecture.md ("Корзина и кэш — в Redis"). Unlike
	// internal/catalog's Cache field, a nil Redis here is not a supported
	// degraded mode: there is nothing else to fall back to for cart state.
	Redis    *redis.Client
	Products ProductStore

	// PublicMediaBaseURL is config.Config.S3PublicURL, used to resolve a
	// line's primary image into a public read URL via media.ToWire.
	PublicMediaBaseURL string

	// TTL overrides DefaultTTL when set (tests use a short TTL).
	TTL time.Duration
}

func (s *Service) ttl() time.Duration {
	if s.TTL > 0 {
		return s.TTL
	}
	return DefaultTTL
}

func cartKey(customerID int64) string {
	return fmt.Sprintf("cart:%d", customerID)
}

// loadRecord returns the stored cart for customerID, or an empty one (never
// an error) when no key exists yet — GetCart on a customer with no cart is
// a valid 200 with an empty Cart, per the contract, not a 404.
func (s *Service) loadRecord(ctx context.Context, customerID int64) (*record, error) {
	raw, err := s.Redis.Get(ctx, cartKey(customerID)).Bytes()
	if errors.Is(err, redis.Nil) {
		return &record{Items: map[string]int{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load cart: %w", err)
	}
	var rec record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("decode cart: %w", err)
	}
	if rec.Items == nil {
		rec.Items = map[string]int{}
	}
	return &rec, nil
}

// saveRecord persists rec and refreshes the sliding TTL in one SET — see
// DefaultTTL's doc comment for why a mutation always does both together
// (a plain SET with an expiry both replaces the value and resets the clock,
// so no separate EXPIRE call is needed).
func (s *Service) saveRecord(ctx context.Context, customerID int64, rec *record) error {
	rec.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode cart: %w", err)
	}
	if err := s.Redis.Set(ctx, cartKey(customerID), raw, s.ttl()).Err(); err != nil {
		return fmt.Errorf("save cart: %w", err)
	}
	return nil
}

// GetCart implements GET /cart. A bare read never touches the TTL — only a
// mutation does (see DefaultTTL's doc comment) — so merely opening the Web
// App and looking at the cart doesn't itself keep an otherwise-abandoned
// cart alive forever.
func (s *Service) GetCart(ctx context.Context, customerID int64) (*openapi.Cart, error) {
	rec, err := s.loadRecord(ctx, customerID)
	if err != nil {
		return nil, err
	}
	return s.buildWire(ctx, rec)
}

// AddItem implements POST /cart/items: additive (adds quantity to any
// existing line for productID) per the contract's addCartItem description —
// PATCH .../items/{productId} is the dedicated "set an absolute quantity"
// operation.
func (s *Service) AddItem(ctx context.Context, customerID, productID int64, quantity int) (*openapi.Cart, error) {
	if productID < 1 {
		return nil, &ValidationError{Field: "product_id", Issue: "must be a positive integer"}
	}
	if quantity < 1 {
		return nil, &ValidationError{Field: "quantity", Issue: "must be at least 1"}
	}

	snap, err := s.snapshot(ctx, productID)
	if err != nil {
		return nil, err
	}

	rec, err := s.loadRecord(ctx, customerID)
	if err != nil {
		return nil, err
	}
	key := strconv.FormatInt(productID, 10)
	newQuantity := rec.Items[key] + quantity
	if newQuantity > snap.Stock {
		return nil, ErrInsufficientStock
	}
	rec.Items[key] = newQuantity

	if err := s.saveRecord(ctx, customerID, rec); err != nil {
		return nil, err
	}
	return s.buildWire(ctx, rec)
}

// UpdateItem implements PATCH /cart/items/{productId}: sets the line to
// exactly quantity (not additive) per the contract. It 404s when productID
// isn't currently a line in this cart, OR the product no longer exists/is
// inactive in the catalog — the contract documents a single 404 for this
// operation without distinguishing the two cases, so Service doesn't invent
// a distinction the wire format has no room to carry.
func (s *Service) UpdateItem(ctx context.Context, customerID, productID int64, quantity int) (*openapi.Cart, error) {
	if quantity < 1 {
		return nil, &ValidationError{Field: "quantity", Issue: "must be at least 1 — use DELETE to remove the line"}
	}

	rec, err := s.loadRecord(ctx, customerID)
	if err != nil {
		return nil, err
	}
	key := strconv.FormatInt(productID, 10)
	if _, exists := rec.Items[key]; !exists {
		return nil, ErrLineNotFound
	}

	snap, err := s.snapshot(ctx, productID)
	if err != nil {
		return nil, err
	}
	if quantity > snap.Stock {
		return nil, ErrInsufficientStock
	}
	rec.Items[key] = quantity

	if err := s.saveRecord(ctx, customerID, rec); err != nil {
		return nil, err
	}
	return s.buildWire(ctx, rec)
}

// RemoveItem implements DELETE /cart/items/{productId}. Deliberately never
// consults the catalog: a customer must always be able to delete a stale
// line even if the underlying product was deleted or deactivated — the one
// mutation in this package with no ProductStore dependency.
func (s *Service) RemoveItem(ctx context.Context, customerID, productID int64) (*openapi.Cart, error) {
	rec, err := s.loadRecord(ctx, customerID)
	if err != nil {
		return nil, err
	}
	key := strconv.FormatInt(productID, 10)
	if _, exists := rec.Items[key]; !exists {
		return nil, ErrLineNotFound
	}
	delete(rec.Items, key)

	if err := s.saveRecord(ctx, customerID, rec); err != nil {
		return nil, err
	}
	return s.buildWire(ctx, rec)
}

// ClearCart implements DELETE /cart. Deleting the key outright (rather than
// saving an empty record) is equivalent from the client's point of view —
// GET /cart on a missing key already returns an empty Cart — and leaves
// nothing in Redis to expire later.
func (s *Service) ClearCart(ctx context.Context, customerID int64) error {
	if err := s.Redis.Del(ctx, cartKey(customerID)).Err(); err != nil {
		return fmt.Errorf("clear cart: %w", err)
	}
	return nil
}

// RawItems returns customerID's cart as plain product_id -> quantity lines,
// with no re-pricing or catalog validation against buildWire's live data
// (see that method's doc comment). internal/orders' checkout transaction
// needs exactly this raw shape to run its own stock-locked pricing inside a
// single Postgres transaction — not cart's read-time re-priced openapi.Cart
// DTO, which is re-derived from live catalog data on every read and would
// tangle checkout's own pricing with cart's independent caching concern.
// This is the one place Redis's cart key format is decoded (see record's own
// doc comment), so callers reach this method rather than re-implementing
// cart's key parsing.
func (s *Service) RawItems(ctx context.Context, customerID int64) (map[int64]int, error) {
	rec, err := s.loadRecord(ctx, customerID)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int, len(rec.Items))
	for key, qty := range rec.Items {
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil {
			continue // defensive: a corrupt key can't arise from this package's own writes.
		}
		out[id] = qty
	}
	return out, nil
}

// snapshot fetches a single product's live catalog data, translating both
// "not found" and "inactive" into the uniform ErrProductNotFound — see that
// error's doc comment for why the two are never distinguished.
func (s *Service) snapshot(ctx context.Context, productID int64) (*ProductSnapshot, error) {
	snapshots, err := s.Products.GetProductSnapshots(ctx, []int64{productID})
	if err != nil {
		return nil, fmt.Errorf("load product snapshot: %w", err)
	}
	snap, ok := snapshots[productID]
	if !ok || !snap.IsActive {
		return nil, ErrProductNotFound
	}
	return &snap, nil
}

// buildWire re-prices/re-validates every stored line against live catalog
// data and assembles the openapi.Cart response — per the contract, prices
// are "live catalog prices, refreshed on every read (not frozen — freezing
// happens at checkout)".
//
// A line whose product no longer exists or is no longer active is silently
// excluded from the response (and from subtotal/item_count) but left
// untouched in the underlying Redis record. This is a judgment call issue
// #7 asked to be made explicitly: excluding is lower-surprise than either
// erroring the whole GET /cart over one bad line, or silently deleting data
// the customer never asked to remove. If the product becomes active again
// later the line simply reappears; otherwise the customer's next explicit
// removeCartItem cleans it up for good.
//
// Stock is NOT re-checked here — only at mutation time (AddItem/UpdateItem)
// and, later, at checkout (out of scope for this task). A stored quantity
// that now exceeds current stock (because stock dropped after the line was
// added) is displayed as-is rather than silently clamped: reconciling that
// mismatch is checkout's job, not a read endpoint's.
func (s *Service) buildWire(ctx context.Context, rec *record) (*openapi.Cart, error) {
	ids := make([]int64, 0, len(rec.Items))
	for key := range rec.Items {
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil {
			continue // defensive: a corrupt key can't arise from this package's own writes.
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	snapshots, err := s.Products.GetProductSnapshots(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("load product snapshots: %w", err)
	}

	items := make([]openapi.CartItem, 0, len(ids))
	var subtotalCents int64
	var itemCount int
	for _, id := range ids {
		snap, ok := snapshots[id]
		if !ok || !snap.IsActive {
			continue
		}
		qty := rec.Items[strconv.FormatInt(id, 10)]
		priceCents, err := moneyToCents(snap.Price)
		if err != nil {
			return nil, fmt.Errorf("parse product price: %w", err)
		}
		lineCents := priceCents * int64(qty)
		subtotalCents += lineCents
		itemCount += qty

		var img *openapi.Media
		if snap.Image != nil {
			wire := media.ToWire(*snap.Image, s.PublicMediaBaseURL)
			img = &wire
		}

		items = append(items, openapi.CartItem{
			ProductId: id,
			Name:      snap.Name,
			Price:     snap.Price,
			Quantity:  qty,
			Image:     img,
			LineTotal: centsToMoney(lineCents),
		})
	}

	return &openapi.Cart{
		Items:     items,
		Subtotal:  centsToMoney(subtotalCents),
		ItemCount: itemCount,
		UpdatedAt: rec.UpdatedAt,
	}, nil
}
