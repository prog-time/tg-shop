-- +goose Up
-- 00007_orders.sql created orders.status as free-form TEXT defaulting to
-- 'new', with no constraint on its values. That predates
-- docs/api/openapi.yaml's OrderStatus enum (already a shipped contract):
-- pending_payment, paid, processing, shipped, delivered, cancelled, refunded.
-- 'new' is not a member of it, and nothing in the schema would catch a wrong
-- value at write time. Issue #8's checkout transaction (about to be built)
-- would otherwise inherit the bad default.
--
-- The default becomes 'pending_payment': there is no payment_methods.provider
-- value for cash-on-delivery (provider is enum [telegram, yookassa, stripe]
-- only, see openapi.yaml), so every order plausibly starts awaiting payment
-- regardless of method. Payment initiation itself is out of scope here.
--
-- docs/architecture.md's "Жизненный цикл заказа" diagram uses a third,
-- different vocabulary (created, awaiting_payment, confirmed, ...). That
-- diagram is explicitly self-described there as indicative ("зафиксирован в
-- коде orders"), so the committed API contract's enum -- not the diagram --
-- is the source of truth this migration aligns the schema to. The diagram
-- itself needs a follow-up documentation fix to match (tracked separately,
-- to be done by whoever implements the orders module for issue #8).
--
-- orders is empty pre-launch (no seed data inserts into it anywhere in this
-- migration set, verified by inspection and by the integration test run
-- documented in the issue #8 completion report), so changing the default and
-- adding the CHECK is a plain, non-locking, no-backfill ALTER TABLE.
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'pending_payment';

ALTER TABLE orders ADD CONSTRAINT orders_status_check
    CHECK (status IN ('pending_payment', 'paid', 'processing', 'shipped', 'delivered', 'cancelled', 'refunded'));

-- +goose Down
ALTER TABLE orders DROP CONSTRAINT orders_status_check;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
