package notifications

import (
	"context"
	"sync"

	amqp "github.com/rabbitmq/amqp091-go"
)

// fakeDispatchStore is an in-memory DispatchStore used by consumer_test.go
// so Consumer's check-send-mark logic can be exercised without a live
// Postgres connection — same rationale as internal/media/fake_store_test.go.
// The SQL itself is exercised for real separately (see
// repo_integration_test.go).
type fakeDispatchStore struct {
	mu         sync.Mutex
	dispatched map[int64]bool
	checkErr   error
	markErr    error
}

func newFakeDispatchStore() *fakeDispatchStore {
	return &fakeDispatchStore{dispatched: map[int64]bool{}}
}

var _ DispatchStore = (*fakeDispatchStore)(nil)

func (f *fakeDispatchStore) IsDispatched(_ context.Context, outboxID int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.checkErr != nil {
		return false, f.checkErr
	}
	return f.dispatched[outboxID], nil
}

func (f *fakeDispatchStore) MarkDispatched(_ context.Context, outboxID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.markErr != nil {
		return f.markErr
	}
	f.dispatched[outboxID] = true
	return nil
}

// fakeTelegramCall records one SendMessage invocation.
type fakeTelegramCall struct {
	chatID int64
	text   string
}

// fakeTelegram is an in-memory TelegramClient used by consumer_test.go.
type fakeTelegram struct {
	mu    sync.Mutex
	calls []fakeTelegramCall
	err   error
}

var _ TelegramClient = (*fakeTelegram)(nil)

func (f *fakeTelegram) SendMessage(_ context.Context, chatID int64, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeTelegramCall{chatID: chatID, text: text})
	return f.err
}

func (f *fakeTelegram) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// fakePublishedMsg records one call made to fakePublisher.PublishWithContext.
type fakePublishedMsg struct {
	exchange, key string
	headers       amqp.Table
	body          []byte
}

// fakePublisher is an in-memory Publisher used by consumer_test.go so
// Consumer's retry/DLQ routing can be exercised without a live RabbitMQ
// channel.
type fakePublisher struct {
	mu        sync.Mutex
	published []fakePublishedMsg
	err       error
}

var _ Publisher = (*fakePublisher)(nil)

func (f *fakePublisher) PublishWithContext(_ context.Context, exchange, key string, _, _ bool, msg amqp.Publishing) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.published = append(f.published, fakePublishedMsg{exchange: exchange, key: key, headers: msg.Headers, body: msg.Body})
	return nil
}

// fakeAcknowledger implements amqp.Acknowledger so tests can construct a
// synthetic amqp.Delivery without a live RabbitMQ connection — the same
// technique amqp091-go itself uses internally to back a real Delivery.
type fakeAcknowledger struct {
	mu      sync.Mutex
	acked   []uint64
	nacked  []fakeNackCall
	rejects []fakeRejectCall
}

type fakeNackCall struct {
	tag               uint64
	multiple, requeue bool
}

type fakeRejectCall struct {
	tag     uint64
	requeue bool
}

var _ amqp.Acknowledger = (*fakeAcknowledger)(nil)

func (f *fakeAcknowledger) Ack(tag uint64, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acked = append(f.acked, tag)
	return nil
}

func (f *fakeAcknowledger) Nack(tag uint64, multiple, requeue bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nacked = append(f.nacked, fakeNackCall{tag: tag, multiple: multiple, requeue: requeue})
	return nil
}

func (f *fakeAcknowledger) Reject(tag uint64, requeue bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rejects = append(f.rejects, fakeRejectCall{tag: tag, requeue: requeue})
	return nil
}
