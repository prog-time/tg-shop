-- +goose Up
-- Idempotency marker for the notifications consumer (issue #8 acceptance
-- criteria: a redelivered message must not send a second notification).
-- RabbitMQ is at-least-once delivery: a consumer crash after sendMessage but
-- before ack redelivers the same outbox event. docs/architecture.md rules out
-- Redis for this ("Redis не является очередью", and by the same "одна БД,
-- один владелец" logic it is not a durable system-of-record either) -- the
-- marker must be a durable Postgres row, since PostgreSQL is the project's
-- only durable store owned by the Go codebase.
--
-- outbox.id is the natural idempotency key: it is already the unique
-- identifier of the domain event the relay publishes, and the AMQP message
-- body carries that same id. The consumer does, in this order:
--   1. SELECT EXISTS(SELECT 1 FROM notification_dispatches WHERE outbox_id = $1)
--      -- if true, this event was already dispatched: skip straight to ack,
--      -- no second call to the Telegram API.
--   2. call the Telegram sendMessage API
--   3. only after a successful (2xx, {"ok":true}) response:
--        INSERT INTO notification_dispatches (outbox_id) VALUES ($1)
--        ON CONFLICT (outbox_id) DO NOTHING
--      then ack.
-- The marker is deliberately written *after* the send, not before. Marking
-- before sending (mark-then-send) would let a crash between the insert and
-- the actual Telegram call silently and permanently drop a customer's order
-- confirmation -- the row says "sent" forever, and no redelivery will ever
-- retry it. Checking then sending then marking accepts a narrower trade-off
-- instead: two near-simultaneous redeliveries can both pass the check before
-- either inserts, so in theory both could send. That race is single-instance
-- only (this worker never runs more than one replica) and its worst case is
-- a duplicate message, not a silently missing one -- an acceptable ceiling
-- given the "no missing confirmation" requirement is the acceptance
-- criterion that matters, not "impossible under any redelivery timing."
--
-- ON DELETE CASCADE on the outbox FK: outbox rows are never deleted by any
-- module in this codebase (the relay only ever flips status to 'published',
-- see 00001_outbox.sql) -- but if outbox rows were ever pruned by a future
-- retention job, a dangling dispatch row referencing a deleted outbox id
-- would be dead weight with no way to reach it again (an event that no
-- longer exists cannot be redelivered). CASCADE keeps that pruning simple and
-- correct without requiring the retention job to know about this table too.
-- NO ACTION would just move the coupling from "FK cascades" to "retention job
-- must remember this table exists", which is worse.
CREATE TABLE notification_dispatches (
    outbox_id     BIGINT      NOT NULL PRIMARY KEY REFERENCES outbox (id) ON DELETE CASCADE,
    dispatched_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE notification_dispatches;
