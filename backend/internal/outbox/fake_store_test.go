package outbox

import (
	"context"
	"sync"

	amqp "github.com/rabbitmq/amqp091-go"
)

// fakeStore is an in-memory Store used by relay_test.go so Relay's
// publish-then-mark logic can be exercised without a live Postgres
// connection — same rationale as internal/media/fake_store_test.go. The SQL
// itself is exercised for real separately (see repo_integration_test.go).
type fakeStore struct {
	mu        sync.Mutex
	rows      []Row
	published map[int64]bool
	fetchErr  error
	markErr   error
}

func newFakeStore(rows ...Row) *fakeStore {
	return &fakeStore{rows: rows, published: map[int64]bool{}}
}

var _ Store = (*fakeStore)(nil)

func (f *fakeStore) FetchPending(_ context.Context, limit int) ([]Row, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	var out []Row
	for _, row := range f.rows {
		if f.published[row.ID] {
			continue
		}
		out = append(out, row)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (f *fakeStore) MarkPublished(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.markErr != nil {
		return f.markErr
	}
	f.published[id] = true
	return nil
}

func (f *fakeStore) isPublished(id int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.published[id]
}

// publishedMsg records one call made to fakePublisher.PublishWithContext.
type publishedMsg struct {
	exchange, key string
	body          []byte
}

// fakePublisher is an in-memory Publisher used by relay_test.go so Relay can
// be exercised without a live RabbitMQ channel.
type fakePublisher struct {
	mu        sync.Mutex
	published []publishedMsg
	err       error
}

var _ Publisher = (*fakePublisher)(nil)

func (f *fakePublisher) PublishWithContext(_ context.Context, exchange, key string, _, _ bool, msg amqp.Publishing) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.published = append(f.published, publishedMsg{exchange: exchange, key: key, body: msg.Body})
	return nil
}
