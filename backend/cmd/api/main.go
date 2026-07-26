// Command api is the Backend API: all business logic and the single owner of
// the database. It applies migrations on startup, then serves HTTP.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/prog-time/tg-shop/backend/internal/auth"
	"github.com/prog-time/tg-shop/backend/internal/cart"
	"github.com/prog-time/tg-shop/backend/internal/catalog"
	"github.com/prog-time/tg-shop/backend/internal/config"
	"github.com/prog-time/tg-shop/backend/internal/content"
	"github.com/prog-time/tg-shop/backend/internal/delivery"
	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/logging"
	"github.com/prog-time/tg-shop/backend/internal/media"
	"github.com/prog-time/tg-shop/backend/internal/orders"
	"github.com/prog-time/tg-shop/backend/internal/postgres"
	redisx "github.com/prog-time/tg-shop/backend/internal/redis"
	"github.com/prog-time/tg-shop/backend/migrations"
)

func main() {
	if err := run(); err != nil {
		slog.Error("api exited with error", "err", err)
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
	if err := cfg.RequireAuth(); err != nil {
		return err
	}
	if err := cfg.RequireMedia(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// api is the sole owner of the schema — apply migrations before serving.
	if err := postgres.Migrate(cfg.DatabaseURL, migrations.FS); err != nil {
		return err
	}
	log.Info("migrations applied")

	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	rdb, err := redisx.New(ctx, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()

	// One S3Config, two clients: NewPublicClient signs against S3_PUBLIC_URL
	// (browser-facing presigned uploads), NewInternalClient talks to
	// S3_ENDPOINT (server-side StatObject in ConfirmMedia) — see
	// docs/architecture.md's presigned-URL rule and internal/media/s3.go's
	// doc comments for why the two must never be swapped.
	s3Cfg := media.S3Config{
		PublicEndpoint:   cfg.S3PublicURL,
		InternalEndpoint: cfg.S3Endpoint,
		Region:           cfg.S3Region,
		AccessKey:        cfg.S3AccessKey,
		SecretKey:        cfg.S3SecretKey,
		UsePathStyle:     cfg.S3UsePathStyle,
	}
	publicS3, err := media.NewPublicClient(s3Cfg)
	if err != nil {
		return fmt.Errorf("build public S3 client: %w", err)
	}
	internalS3, err := media.NewInternalClient(s3Cfg)
	if err != nil {
		return fmt.Errorf("build internal S3 client: %w", err)
	}

	r := newRouter(log, map[string]httpx.Checker{
		"postgres": func(ctx context.Context) error { return pool.Ping(ctx) },
		"redis":    func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
	}, cfg, pool, rdb, publicS3, internalS3)

	return httpx.Run(ctx, log, config.EnvOr("API_ADDR", ":8080"), r)
}

// newRouter builds the full HTTP router: liveness/readiness/metrics (as
// before) plus the contract surface mounted under /api/v1. cfg supplies the
// Auth Module's secrets (BOT_TOKEN, JWT_SECRET) and every module's public
// media base URL (S3_PUBLIC_URL); pool backs internal/auth,
// internal/catalog, internal/content, internal/cart, internal/media,
// internal/delivery and internal/orders' Repos; rdb backs internal/catalog
// and internal/content's read-through
// cache (Redis is cache-only there, see docs/architecture.md — a nil rdb,
// as in tests that don't exercise caching, simply disables it, never
// source-of-truth reads) AND, distinctly, internal/cart's sole system of
// record for cart state and internal/media's issued-upload tracking
// (neither has a "disabled" mode — cart/media route tests that need a real
// Redis use a fresh miniredis-backed client in their own package, not this
// router). publicS3/internalS3 back internal/media's presign/verify calls —
// see cmd/api's run() for why there are two distinct S3 clients. pool, rdb,
// publicS3 and internalS3 may be nil in tests that only exercise routes
// without a domain handler behind them (e.g. /healthz, the 501 catch-all) —
// NewRepo wraps a nil pool lazily and nothing in those tests calls a Repo or
// S3 method.
func newRouter(log *slog.Logger, ready map[string]httpx.Checker, cfg *config.Config, pool *pgxpool.Pool, rdb *redis.Client, publicS3 media.Presigner, internalS3 media.StatObjecter) *chi.Mux {
	r := httpx.BaseRouter(ready)

	api := chi.NewRouter()
	api.Use(httpx.RequestID)
	api.Use(httpx.Logging(log))
	api.Use(httpx.Recoverer(log))

	authRepo := auth.NewRepo(pool)
	authHandlers := &auth.Handlers{
		Service: &auth.Service{Repo: authRepo, JWTSecret: []byte(cfg.JWTSecret)},
		Log:     log,
	}
	authHandlers.Mount(api, cfg.BotToken, []byte(cfg.JWTSecret))

	catalogHandlers := &catalog.Handlers{
		Service: &catalog.Service{
			Repo:               catalog.NewRepo(pool),
			Cache:              rdb,
			PublicMediaBaseURL: cfg.S3PublicURL,
		},
		Log: log,
	}
	catalogHandlers.Mount(api, cfg.BotToken)

	contentHandlers := &content.Handlers{
		Service: &content.Service{
			Repo:               content.NewRepo(pool),
			Cache:              rdb,
			PublicMediaBaseURL: cfg.S3PublicURL,
		},
		Log: log,
	}
	contentHandlers.Mount(api, cfg.BotToken)

	cartHandlers := &cart.Handlers{
		Service: &cart.Service{
			Redis:              rdb,
			Products:           cart.NewRepo(pool),
			PublicMediaBaseURL: cfg.S3PublicURL,
		},
		Log: log,
	}
	cartHandlers.Mount(api, cfg.BotToken)

	mediaHandlers := &media.Handlers{
		Service: &media.Service{
			Repo:          media.NewRepo(pool),
			PublicS3:      publicS3,
			InternalS3:    internalS3,
			Bucket:        cfg.S3Bucket,
			PublicBaseURL: cfg.S3PublicURL,
			Pending:       rdb,
		},
		Log: log,
	}
	mediaHandlers.Mount(api, []byte(cfg.JWTSecret), authRepo)

	// delivery is wired before orders: orders.Service.Delivery composes
	// *delivery.Service directly (docs/architecture.md L3: "orders" calls
	// "delivery" to compute cost) — the same Quote method backs both the
	// standalone POST /delivery-quotes preview and checkout's real,
	// stock-locked recomputation.
	deliveryService := &delivery.Service{
		Repo: delivery.NewRepo(pool),
		Cart: cartHandlers.Service,
	}
	deliveryHandlers := &delivery.Handlers{Service: deliveryService, Log: log}
	deliveryHandlers.Mount(api, cfg.BotToken)

	ordersHandlers := &orders.Handlers{
		Service: &orders.Service{
			Repo:      orders.NewRepo(pool),
			Cart:      cartHandlers.Service,
			Customers: authRepo,
			Delivery:  deliveryService,
		},
		Log: log,
	}
	ordersHandlers.Mount(api, cfg.BotToken)

	// Every other domain handler is still unimplemented (see
	// docs/api/openapi.yaml, 49 paths / 79 ops). Domain routers implement
	// openapi.StrictServerInterface (internal/openapi/openapi.gen.go,
	// generated via `go generate ./...` per ADR-005) and mount their routes
	// here, incrementally replacing this catch-all as each domain slice
	// lands (issue #9+). Storefront routes apply auth.RequireInitData,
	// admin routes apply auth.RequireAdminJWT (internal/auth), matching the
	// `initData`/`adminJWT` security schemes in docs/api/openapi.yaml — the
	// auth module (issue #5), the catalog/content read modules (issue #6),
	// the cart/media modules (issue #7), and the delivery/orders checkout
	// modules (issue #8) are the slices wired for real so far.
	api.HandleFunc("/*", httpx.NotImplemented)
	api.NotFound(httpx.NotImplemented)
	api.MethodNotAllowed(httpx.NotImplemented)

	r.Mount("/api/v1", api)
	return r
}
