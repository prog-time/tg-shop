// Command worker runs background jobs: the outbox relay and the RabbitMQ
// consumers (notifications, payments, facet rebuilds). It has no inbound
// routes exposed by the proxy — only /healthz and /metrics for observability.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prog-time/tg-shop/backend/internal/config"
	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/logging"
	"github.com/prog-time/tg-shop/backend/internal/notifications"
	"github.com/prog-time/tg-shop/backend/internal/outbox"
	"github.com/prog-time/tg-shop/backend/internal/postgres"
	"github.com/prog-time/tg-shop/backend/internal/rabbit"
)

var errRabbitClosed = errors.New("rabbitmq connection closed")

func main() {
	if err := run(); err != nil {
		slog.Error("worker exited with error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := logging.New(cfg.LogLevel)

	if err := cfg.RequireDB(); err != nil {
		return err
	}
	// worker needs BOT_TOKEN just as much as api does — the notifications
	// consumer calls the Bot API's sendMessage directly. RequireAuth also
	// validates JWT_SECRET, which worker never uses itself, but both
	// binaries share the same ENV in this project's single-.env deployment
	// (see docker-compose.yml), so validating the pair here costs nothing
	// and keeps this check consistent with cmd/api/main.go's.
	if err := cfg.RequireAuth(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	conn, err := rabbit.Dial(cfg.RabbitURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	relayCh, err := conn.Channel()
	if err != nil {
		return fmt.Errorf("open outbox relay channel: %w", err)
	}
	defer func() { _ = relayCh.Close() }()

	consumeCh, err := conn.Channel()
	if err != nil {
		return fmt.Errorf("open notifications consumer channel: %w", err)
	}
	defer func() { _ = consumeCh.Close() }()

	if err := rabbit.DeclareTopology(relayCh); err != nil {
		return fmt.Errorf("declare rabbitmq topology: %w", err)
	}

	// Fair dispatch: never let RabbitMQ push more than one unacked
	// notification to this consumer at a time. sendMessage is a slow
	// outbound HTTP call; without this a burst of order.created events
	// would all be pushed to the client at once and queue up in memory here
	// instead of staying safely in RabbitMQ.
	if err := consumeCh.Qos(1, 0, false); err != nil {
		return fmt.Errorf("set notifications consumer qos: %w", err)
	}

	deliveries, err := consumeCh.Consume(rabbit.QueueNotifications, "worker-notifications", false, false, false, false, nil)
	if err != nil {
		return fmt.Errorf("consume %s: %w", rabbit.QueueNotifications, err)
	}

	relay := &outbox.Relay{
		Store:        outbox.NewRepo(pool),
		Publisher:    relayCh,
		Exchange:     rabbit.ExchangeDomainEvents,
		Logger:       log,
		PollInterval: 2 * time.Second,
	}
	go relay.Run(ctx)

	consumer := &notifications.Consumer{
		Publisher:  consumeCh,
		Dispatches: notifications.NewRepo(pool),
		Telegram:   notifications.NewBotClient(cfg.BotToken),
		Logger:     log,
	}
	go consumer.Run(ctx, deliveries)

	r := httpx.BaseRouter(map[string]httpx.Checker{
		"postgres": func(ctx context.Context) error { return pool.Ping(ctx) },
		"rabbitmq": func(context.Context) error {
			if conn.IsClosed() {
				return errRabbitClosed
			}
			return nil
		},
	})

	return httpx.Run(ctx, log, config.EnvOr("WORKER_ADDR", ":8082"), r)
}
