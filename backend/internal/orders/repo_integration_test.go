package orders

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/migrations"
)

// TestRepo_Integration exercises Repo's actual SQL against a real PostgreSQL
// instance, mirroring internal/auth's repo_integration_test.go pattern: gated
// behind TEST_DATABASE_URL, run against a throwaway postgres:17-alpine
// container. This is the one place the actual `SELECT ... FOR UPDATE` row
// locking is validated for real — fakeStore (fake_store_test.go) cannot
// exercise genuine Postgres row-lock/concurrency behavior.
func TestRepo_Integration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping real-Postgres repository test (see doc comment)")
	}

	if err := postgres.Migrate(dsn, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)

	repo := NewRepo(pool)

	// fixture seeds one category, one field_definitions row (dictionary
	// type), one dictionary_values row, one product referencing both, one
	// payment_methods row, and one users row — everything CreateOrder's
	// checkout transaction touches — and registers cleanup for all of it.
	type fixture struct {
		userID           int64
		productID        int64
		categoryID       int64
		fieldDefID       int64
		dictValueID      int64
		paymentMethodID  int64
		deliveryMethodID int64
	}
	seed := func(t *testing.T, telegramID int64) fixture {
		t.Helper()
		var f fixture

		if err := pool.QueryRow(ctx, `
			INSERT INTO users (telegram_id, first_name) VALUES ($1, 'Integration') RETURNING id
		`, telegramID).Scan(&f.userID); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM users WHERE id = $1`, f.userID) })

		if err := pool.QueryRow(ctx, `
			INSERT INTO categories (name, slug) VALUES ('Integration Category', $1) RETURNING id
		`, uniqueSlug("category", telegramID)).Scan(&f.categoryID); err != nil {
			t.Fatalf("insert category: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM categories WHERE id = $1`, f.categoryID) })

		var dictionaryID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO dictionaries (name, code) VALUES ('Integration Colors', $1) RETURNING id
		`, uniqueSlug("dict", telegramID)).Scan(&dictionaryID); err != nil {
			t.Fatalf("insert dictionary: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM dictionaries WHERE id = $1`, dictionaryID) })

		if err := pool.QueryRow(ctx, `
			INSERT INTO dictionary_values (dictionary_id, value) VALUES ($1, 'Red') RETURNING id
		`, dictionaryID).Scan(&f.dictValueID); err != nil {
			t.Fatalf("insert dictionary value: %v", err)
		}

		if err := pool.QueryRow(ctx, `
			INSERT INTO field_definitions (category_id, dictionary_id, code, label, type)
			VALUES ($1, $2, 'color', 'Color', 'dictionary') RETURNING id
		`, f.categoryID, dictionaryID).Scan(&f.fieldDefID); err != nil {
			t.Fatalf("insert field definition: %v", err)
		}
		// Registered after the category/dictionary cleanups above so it runs
		// BEFORE them (t.Cleanup is LIFO): field_definitions.dictionary_id is
		// ON DELETE RESTRICT (migration 00003), so the dictionary cleanup
		// above would otherwise fail while this row still references it.
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM field_definitions WHERE id = $1`, f.fieldDefID) })

		if err := pool.QueryRow(ctx, `
			INSERT INTO products (category_id, name, slug, price, stock, attributes, is_active)
			VALUES ($1, 'Integration Shoe', $2, 19.99, 5, $3::jsonb, true)
			RETURNING id
		`, f.categoryID, uniqueSlug("product", telegramID), mustJSON(t, map[string]any{})).Scan(&f.productID); err != nil {
			t.Fatalf("insert product: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM products WHERE id = $1`, f.productID) })

		if err := pool.QueryRow(ctx, `
			INSERT INTO payment_methods (name, code, provider, is_active)
			VALUES ('Integration YooKassa', $1, 'yookassa', true) RETURNING id
		`, uniqueSlug("payment", telegramID)).Scan(&f.paymentMethodID); err != nil {
			t.Fatalf("insert payment method: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM payment_methods WHERE id = $1`, f.paymentMethodID) })

		if err := pool.QueryRow(ctx, `
			INSERT INTO delivery_methods (name, code, price, is_active)
			VALUES ('Integration Standard', $1, 0.00, true) RETURNING id
		`, uniqueSlug("delivery", telegramID)).Scan(&f.deliveryMethodID); err != nil {
			t.Fatalf("insert delivery method: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM delivery_methods WHERE id = $1`, f.deliveryMethodID) })

		// Set the product's attributes to reference the dictionary value,
		// keyed by field_definition_id per the products.attributes contract.
		colorAttrs := map[string]any{}
		colorAttrs[itoa(f.fieldDefID)] = []int64{f.dictValueID}
		if _, err := pool.Exec(ctx, `UPDATE products SET attributes = $1::jsonb WHERE id = $2`, mustJSON(t, colorAttrs), f.productID); err != nil {
			t.Fatalf("set product attributes: %v", err)
		}

		return f
	}

	t.Run("CreateOrder_LocksDecrementsAndSnapshots", func(t *testing.T) {
		f := seed(t, 700000001)

		var orderID int64
		t.Cleanup(func() {
			if orderID != 0 {
				mustExec(t, ctx, pool, `DELETE FROM orders WHERE id = $1`, orderID)
			}
		})

		tx, err := repo.Begin(ctx)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}

		locked, err := repo.LockProductForUpdate(ctx, tx, f.productID)
		if err != nil {
			t.Fatalf("LockProductForUpdate: %v", err)
		}
		if locked.Stock != 5 || !locked.IsActive || locked.CategoryID != f.categoryID {
			t.Fatalf("unexpected locked product: %+v", locked)
		}

		if err := repo.DecrementStock(ctx, tx, f.productID, 2); err != nil {
			t.Fatalf("DecrementStock: %v", err)
		}

		fieldDefs, err := repo.ListFieldDefinitionsByCategoryIDs(ctx, tx, []int64{f.categoryID})
		if err != nil {
			t.Fatalf("ListFieldDefinitionsByCategoryIDs: %v", err)
		}
		if len(fieldDefs) != 1 || fieldDefs[0].ID != f.fieldDefID {
			t.Fatalf("unexpected field definitions: %+v", fieldDefs)
		}

		dictByID, err := repo.ListDictionaryValuesByIDs(ctx, tx, []int64{f.dictValueID})
		if err != nil {
			t.Fatalf("ListDictionaryValuesByIDs: %v", err)
		}
		if dictByID[f.dictValueID].Value != "Red" {
			t.Fatalf("unexpected dictionary value: %+v", dictByID)
		}

		snapshots, err := buildAttributeSnapshots(locked.Attributes, fieldDefs, dictByID)
		if err != nil {
			t.Fatalf("buildAttributeSnapshots: %v", err)
		}
		if len(snapshots) != 1 {
			t.Fatalf("expected 1 attribute snapshot, got %d: %+v", len(snapshots), snapshots)
		}
		colorVal, err := snapshots[0].Value.AsAttributeSnapshotValue0()
		if err != nil || colorVal != "Red" {
			t.Fatalf("expected color snapshot to be the resolved text %q, got %q (err=%v)", "Red", colorVal, err)
		}

		pm, err := repo.GetActivePaymentMethod(ctx, tx, f.paymentMethodID)
		if err != nil {
			t.Fatalf("GetActivePaymentMethod: %v", err)
		}
		if pm.Name != "Integration YooKassa" {
			t.Fatalf("unexpected payment method: %+v", pm)
		}

		header, err := repo.InsertOrder(ctx, tx, InsertOrderParams{
			UserID: f.userID, DeliveryMethodID: f.deliveryMethodID, PaymentMethodID: f.paymentMethodID,
			Total: "39.98", DeliveryNameSnapshot: "Standard", DeliveryPriceSnapshot: "0.00",
			PaymentNameSnapshot: pm.Name,
			Address:             AddressSnapshot{},
		})
		if err != nil {
			t.Fatalf("InsertOrder: %v", err)
		}
		orderID = header.ID

		itemID, err := repo.InsertOrderItem(ctx, tx, header.ID, InsertOrderItemParams{
			ProductID: f.productID, Name: locked.Name, Price: locked.Price, Quantity: 2, Attributes: snapshots,
		})
		if err != nil {
			t.Fatalf("InsertOrderItem: %v", err)
		}
		if itemID == 0 {
			t.Fatal("expected a non-zero order_items id")
		}

		outboxID, err := repo.InsertOutboxEvent(ctx, tx, "order.created", map[string]any{
			"order_id": header.ID, "order_number": OrderNumber(header.ID), "telegram_id": int64(700000001),
			"total": "39.98", "delivery_name": "Standard", "created_at": header.CreatedAt.UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("InsertOutboxEvent: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM outbox WHERE id = $1`, outboxID) })

		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("Commit: %v", err)
		}

		// Stock genuinely decremented in Postgres.
		var stock int
		if err := pool.QueryRow(ctx, `SELECT stock FROM products WHERE id = $1`, f.productID).Scan(&stock); err != nil {
			t.Fatalf("read back stock: %v", err)
		}
		if stock != 3 {
			t.Fatalf("stock = %d, want 3", stock)
		}

		// outbox_id was stamped onto its own row's payload.
		var payload []byte
		if err := pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE id = $1`, outboxID).Scan(&payload); err != nil {
			t.Fatalf("read back outbox payload: %v", err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(payload, &decoded); err != nil {
			t.Fatalf("decode outbox payload: %v", err)
		}
		gotOutboxID, ok := decoded["outbox_id"].(float64)
		if !ok || int64(gotOutboxID) != outboxID {
			t.Fatalf("outbox payload outbox_id = %v, want %d", decoded["outbox_id"], outboxID)
		}

		// GetOrderByID round-trips the snapshot correctly, including the
		// resolved (not id-carrying) attribute text.
		fetched, err := repo.GetOrderByID(ctx, header.ID)
		if err != nil {
			t.Fatalf("GetOrderByID: %v", err)
		}
		if len(fetched.Items) != 1 || fetched.Items[0].Quantity != 2 {
			t.Fatalf("unexpected fetched order: %+v", fetched)
		}
		fetchedColor, err := fetched.Items[0].Attributes[0].Value.AsAttributeSnapshotValue0()
		if err != nil || fetchedColor != "Red" {
			t.Fatalf("expected round-tripped attribute value %q, got %q (err=%v)", "Red", fetchedColor, err)
		}

		// ListOrdersByCustomer finds it too.
		orders, total, err := repo.ListOrdersByCustomer(ctx, f.userID, Filter{Page: 1, Limit: 10, SortField: "created_at", SortDesc: true})
		if err != nil {
			t.Fatalf("ListOrdersByCustomer: %v", err)
		}
		if total != 1 || len(orders) != 1 || orders[0].ID != header.ID {
			t.Fatalf("unexpected list result: total=%d orders=%+v", total, orders)
		}
	})

	t.Run("LockProductForUpdate_MissingReturnsErrNotFound", func(t *testing.T) {
		tx, err := repo.Begin(ctx)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := repo.LockProductForUpdate(ctx, tx, -1); err != ErrNotFound {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("GetActivePaymentMethod_InactiveReturnsErrNotFound", func(t *testing.T) {
		var pmID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO payment_methods (name, code, provider, is_active)
			VALUES ('Integration Retired', 'integration-retired-pm', 'stripe', false) RETURNING id
		`).Scan(&pmID); err != nil {
			t.Fatalf("insert inactive payment method: %v", err)
		}
		t.Cleanup(func() { mustExec(t, ctx, pool, `DELETE FROM payment_methods WHERE id = $1`, pmID) })

		tx, err := repo.Begin(ctx)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if _, err := repo.GetActivePaymentMethod(ctx, tx, pmID); err != ErrNotFound {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("Rollback_LeavesStockUntouched", func(t *testing.T) {
		f := seed(t, 700000002)

		tx, err := repo.Begin(ctx)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		if _, err := repo.LockProductForUpdate(ctx, tx, f.productID); err != nil {
			t.Fatalf("LockProductForUpdate: %v", err)
		}
		if err := repo.DecrementStock(ctx, tx, f.productID, 3); err != nil {
			t.Fatalf("DecrementStock: %v", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("Rollback: %v", err)
		}

		var stock int
		if err := pool.QueryRow(ctx, `SELECT stock FROM products WHERE id = $1`, f.productID).Scan(&stock); err != nil {
			t.Fatalf("read back stock: %v", err)
		}
		if stock != 5 {
			t.Fatalf("stock after rollback = %d, want 5 (unchanged)", stock)
		}
	})
}

var slugMu sync.Mutex
var slugCounter int

func uniqueSlug(prefix string, salt int64) string {
	slugMu.Lock()
	defer slugMu.Unlock()
	slugCounter++
	return prefix + "-" + itoa(salt) + "-" + itoa(int64(slugCounter))
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func mustExec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("cleanup exec %q: %v", sql, err)
	}
}
