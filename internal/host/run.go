// Package main is the LeadKart API binary entrypoint.
//
// Composition root per Mat Ryer 2024 "How I write HTTP services in Go
// after 13 years": big positional NewServer constructor, manual
// dependency wiring, returns http.Handler. No DI container.
//
// Scope: REQUEST PATH ONLY. The API host writes integration events to
// the per-module outbox table; it does NOT poll the outbox or run
// subscribers. Event processing lives in cmd/worker — both the
// outbox forwarder and the subscriber router. Production deploys both
// binaries; dev environments run them as separate processes against a
// shared Postgres + Redis pair.
//
// Required environment (see internal/common/config/AppConfig):
//
//	LEADKART_POSTGRES__DSN        postgres DSN (leadkart_app role)
//	LEADKART_REDIS__ADDR          redis "host:port" (HybridCache L2 + sessions)
//	LEADKART_JWT__KEY_ID          kid header value (e.g. "k1")
//	LEADKART_JWT__SIGNING_KEY     ≥32-byte HS256 secret
//	LEADKART_LISTEN__API          listen address (default ":8080")
//	LEADKART_LISTEN__ADMIN        pprof + metrics listener (default ":9090")
//	LEADKART_REFRESH__ABSOLUTE_TTL  default 336h (14d)
//	LEADKART_HTTP__TRUSTED_PROXIES  CIDRs/IPs whose X-Forwarded-For is believed (default empty = none)
//	LEADKART_RATE_LIMIT__<ROUTE>__PER_MINUTE / __BURST  per-route limits (LOGIN, REFRESH,
//	                              TENANT_REGISTRATION, CHANGE_PASSWORD, ADMIN_PASSWORD_RESET,
//	                              EMAIL_CHANGE)
//	LEADKART_IDENTITY__TEMPORARY_PASSWORD_TTL  an admin's temporary password lifetime (default 24h)
//	LEADKART_CONFIG_FILE          optional YAML overlay before env
package host

import (
	"context"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"golang.org/x/sync/errgroup"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/obs"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	exportsbuilders "github.com/leadkart/leadkart-go/internal/exports/ports/builders"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/leadkart/leadkart-go/internal/purchase/ports/exportfiles"
)

// HTTP server timeouts — public listener tuning per OWASP API Security
// Top 10 (API4: Unrestricted Resource Consumption). Values match the
// stdlib `net/http` recommended defaults adapted for SaaS-style payloads.
const (
	// apiReadHeaderTimeout caps slowloris-style request-header reads.
	apiReadHeaderTimeout = 5 * time.Second
	// apiReadTimeout is the full-request read budget (headers + body).
	apiReadTimeout = 30 * time.Second
	// apiWriteTimeout is the response-write budget. Streaming endpoints
	// (SSE) override per-handler with `http.ResponseController`.
	apiWriteTimeout = 30 * time.Second
	// apiIdleTimeout is the keep-alive idle connection budget.
	apiIdleTimeout = 120 * time.Second
	// apiShutdownTimeout caps how long the server waits for in-flight
	// requests to finish during graceful shutdown (SIGTERM handling).
	apiShutdownTimeout = 30 * time.Second
)

// Health-probe + cache + OTel tunings.
const (
	// healthCheckTimeout — per-checker budget on /ready probes.
	healthCheckTimeout = 2 * time.Second
	// otelShutdownTimeout — OpenTelemetry exporter flush + close.
	otelShutdownTimeout = 10 * time.Second
	// redisPingTimeout caps the boot-time Redis reachability check.
	// Distinct from request-time deadlines: a slow PING at boot is a
	// fail-fast crash, not a tail-latency concern.
	redisPingTimeout = 5 * time.Second
	// hybridCacheL1MaxItems sizes ristretto's MaxCost (entry budget).
	// 10k SecurityStamp entries occupy ~1MB on a 36-char value; well
	// under the 256MB-per-pod default container limit.
	hybridCacheL1MaxItems = 10_000

	// IP rate-limit defaults — per-source-IP token bucket on the
	// public listener. Mirrors security.md "Rate limiting on every
	// mutating endpoint": 10 rps sustained / 60-burst handles legitimate
	// browser bursts (page load fans out to a few endpoints) while
	// throttling brute-force credential stuffing.
	apiIPRatePerSecond = 10.0
	APIIPRateBurst     = 60

	// Member rate-limit defaults — the general bucket of each signed-in member (owner decision 5,
	// 2026-12-08: "normal use never sees 429"). A Team page load is about a dozen calls and a bulk
	// flow ("Activate all" over several pages, an import's chunks) many more; 200 at once and 50 a
	// second refill keep every page and flow clear, while one address holding many member tokens
	// still meets the signed-in ceiling (httpmw.SignedInAddressMultiplier members' worth). The
	// per-route budgets of the credential routes stay where they bite brute force or a sweep.
	APIMemberRatePerSecond = 50.0
	APIMemberRateBurst     = 200
)

// Run is the testable entrypoint per Mat Ryer 2024 — main() resolves
// OS-level concerns (stdin/stdout/args/signals) and delegates here.
func Run(ctx context.Context, stdout *os.File, _ []string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	if err := UseCursorKeys(cfg); err != nil {
		return err
	}

	// OTel SDK install BEFORE the slog logger — obs.NewSlogHandler
	// bridges via otelslog.NewHandler which consults the global
	// LoggerProvider that obs.Setup installs. Wrong order = otelslog
	// binds to the no-op provider + every log record after the bind
	// is dropped from OTLP output even after Setup runs.
	otelShutdown, err := obs.Setup(ctx, cfg.OTel)
	if err != nil {
		return fmt.Errorf("obs: %w", err)
	}

	logger := slog.New(obs.NewSlogHandler(
		slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: slog.LevelInfo}),
		cfg.OTel.ServiceName,
	))
	slog.SetDefault(logger)

	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), otelShutdownTimeout)
		defer cancel()
		if err := otelShutdown(shutdownCtx); err != nil {
			logger.ErrorContext(ctx, "obs shutdown", "err", err)
		}
	}()

	pool, err := pg.NewPool(ctx, cfg.Postgres.DSN, pg.PoolConfig{
		// Production keeps query parameters OFF traces (PII /
		// secret material in identity.persons +
		// refresh_token_families bound args). Per OTel semconv
		// §db.statement.parameters: "MUST NOT be captured by
		// default."
		IncludeQueryParameters: false,
	})
	if err != nil {
		return fmt.Errorf("pgxpool: %w", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("pgxpool ping: %w", err)
	}
	// Fail fast when the database role lacks a privilege the application
	// needs (the grants migration is a no-op when the role did not exist
	// at migration time). One query, run once; names the first missing
	// privilege, never the DSN.
	if err := pg.VerifyApplicationPrivileges(ctx, pool, pg.PrivilegeCheck{Production: cfg.ProductionLike(), Logger: logger}); err != nil {
		return err
	}
	logger.InfoContext(ctx, "postgres connected")
	// Redis client is the single broker for the HybridCache L2 layer
	// (SecurityStamp + future per-resource facades) AND will host the
	// JWT blacklist + impersonation session store + idempotency inbox
	// in v0.3+. Singleton per ADR 0015 + audit-checklist.md §12b
	// "Redis singleton rule" — never per-request, defeats pooling.
	// MaintNotificationsConfig.Mode=Disabled opts out of go-redis 9.19's
	// CLIENT MAINT_NOTIFICATIONS feature (a Redis Enterprise / ElastiCache
	// upgrade-coordination protocol we do not deploy against). The default
	// "auto" mode unconditionally spawns a CircuitBreakerManager goroutine
	// that goleak flags + that we have no use for. Per Redis docs §
	// "Client maintenance notifications" — opt-out for non-Enterprise
	// deployments is the canonical posture.
	redisCli := redis.NewClient(&redis.Options{
		Addr:                     cfg.Redis.Addr,
		Password:                 cfg.Redis.Password,
		DB:                       cfg.Redis.DB,
		MaintNotificationsConfig: &maintnotifications.Config{Mode: maintnotifications.ModeDisabled},
	})
	defer func() { _ = redisCli.Close() }()
	pingCtx, pingCancel := context.WithTimeout(ctx, redisPingTimeout)
	if err := redisCli.Ping(pingCtx).Err(); err != nil {
		pingCancel()
		return fmt.Errorf("redis ping %s: %w", cfg.Redis.Addr, err)
	}
	pingCancel()
	logger.InfoContext(ctx, "redis connected", "addr", cfg.Redis.Addr)

	hybridCache, err := cache.New(cache.Config{
		L1MaxItems: hybridCacheL1MaxItems,
		L2:         redisCli,
		Logger:     logger,
	})
	if err != nil {
		return fmt.Errorf("hybrid cache: %w", err)
	}
	defer hybridCache.Close()

	// A dead worker must be visible from here: the API writes the outbox and the
	// phantom-lockout table, only the worker drains and purges them.
	if err := obs.RegisterBacklogGauges(ctx, pool, logger); err != nil {
		return fmt.Errorf("backlog gauges: %w", err)
	}

	// Every module is wired in its own wire_<module>.go over the same host dependencies: one pool and
	// its transactor, the clock, the logger and the hybrid cache.
	deps := NewDeps(pool, hybridCache, logger, time.Now)
	wiring, err := WireIdentity(deps, cfg)
	if err != nil {
		return fmt.Errorf("build identity app: %w", err)
	}

	// the imports module (the import log and the Import inbox, a projection of the per-row kinds' chunk events) with
	// the modules whose workbook kinds own their keys and their retry: Inventory (ADR 0061), Orders (ADR 0063) and
	// Purchase, composed once (wireImporting)
	importing := WireImporting(deps)

	// NOTE: outbox forwarder + messaging.Router + subscribers.Register
	// live in cmd/worker — see that binary's package doc. The API host
	// only writes integration events (via the per-handler outbox writes
	// inside each command handler); it does NOT poll the outbox or run
	// subscribers. Production deploys both binaries.

	// Three-endpoint health split lives on the admin listener — public
	// API never carries /alive|/ready|/health (per audit-checklist.md
	// §12: probes excluded from public-facing caches).
	health := obs.NewHealth([]obs.HealthChecker{
		obs.HealthCheckerFunc{N: "postgres", Fn: pool.Ping},
		obs.HealthCheckerFunc{N: "redis", Fn: func(ctx context.Context) error {
			return redisCli.Ping(ctx).Err()
		}},
	}, healthCheckTimeout)
	adminSrv := obs.NewAdminServer(cfg.Listen.Admin, health)

	// Canonical public middleware chain (per httpmw doc):
	//   correlation → requestlog → recover → ip-ratelimit → idempotency
	// Per-route auth (RequireFreshStamp) lives inside the mux that
	// PublicChain wraps — auth must run after IP rate-limiting (an
	// unauthenticated brute-force attempt should hit the limiter
	// before we burn cycles on JWT verification) but before
	// idempotency cache lookups (which are tenant-scoped).
	// PostgresStore is durable across restarts + safe across replicas.
	// InMemoryStore (the previous default) loses every record on
	// rollout, defeating the idempotency contract during deploys.
	// ADR 0087: the audit trail over the live route table; the writes the chain refuses before routing
	// are audited too (decision 5), over the same writer.
	auditWriter, routes := audit.NewWriter(pool, logger, time.Now), &RouteIndex{}
	files := append([]tablehttp.Builder{exportfiles.ITC04(importing.Purchase.Queries.Itc04)},
		ordersports.ExportBuilders(tablehttp.NewExporter(logger, time.Now), importing.Orders, logger)...)
	files = append(files, ordersports.ReturnBuilders(tablehttp.NewExporter(logger, time.Now), importing.Orders)...)
	files = append(files, crmports.ExportBuilders(tablehttp.NewExporter(logger, time.Now), WireCrm(deps), bridges.NewMemberNames(deps.Tx), logger)...)
	files = append(files, inventoryports.ExportBuilders(tablehttp.NewExporter(logger, time.Now), importing.Inventory, logger)...)
	files = append(files, purchaseports.ExportBuilders(tablehttp.NewExporter(logger, time.Now), importing.Purchase, logger)...)
	files = append(files, dispatchports.ExportBuilders(tablehttp.NewExporter(logger, time.Now), WireDispatch(deps), logger)...)
	documents, exports, err := wireStoredFiles(ctx, cfg, deps, exportsbuilders.From(files...))
	if err != nil {
		return err
	}
	mwChain, err := BuildPublicChain(cfg, logger, idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now,
		NewRefusalAudit(auditWriter, logger, otel.GetMeterProvider().Meter("leadkart/api"), wiring.Issuer, wiring.StampValidator, routes, time.Now))
	if err != nil {
		return err
	}
	publicHandler := ServedHandler(otelhttp.NewHandler(
		mwChain(NewServer(logger, wiring.App, WirePlatform(deps), importing.Inventory, WireCrm(deps), WireTasks(deps), WireDispatch(deps), importing.Orders, WireNotifications(deps), WireCompanySettings(deps), wiring.Issuer, wiring.StampValidator,
			WithAudit(auditWriter, logger, otel.GetMeterProvider(), time.Now), WithRouteIndex(routes),
			WithStepUpWindow(StaffMfaRequired(cfg), wiring.StampValidator.HoldsSecondFactor),
			WithHome(WireHome(deps)),
			WithPurchase(importing.Purchase),
			WithImports(importing.Imports),
			WithPeople(WirePeople(deps)),
			WithAnalytics(WireAnalytics(deps)),
			documents,
			exports,
			WithBulkImports(wiring.BulkImport))),
		"leadkart-api"))
	srv := &http.Server{
		Addr:              cfg.Listen.API,
		Handler:           publicHandler,
		ReadHeaderTimeout: apiReadHeaderTimeout,
		ReadTimeout:       apiReadTimeout,
		WriteTimeout:      apiWriteTimeout,
		IdleTimeout:       apiIdleTimeout,
	}

	// errgroup orchestrates the long-running goroutines (admin server,
	// public API server, shutdown coordinator). First-error-cancels-rest
	// semantics replace the manual select/errCh + workers.Wait
	// coordination. Outbox forwarder + subscriber router live in
	// cmd/worker.
	g, gctx := errgroup.WithContext(ctx)

	// The impersonation janitor writes the end events the process notices itself (review AUD N2-4); it
	// runs while the server does and stops with gctx.
	g.Go(func() error {
		wiring.Janitor.serve(gctx)
		return nil
	})

	g.Go(func() error {
		logger.Info("admin listening", "addr", cfg.Listen.Admin)
		if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("admin: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		logger.Info("api listening", "addr", cfg.Listen.API)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("api: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		<-gctx.Done()
		logger.Info("api shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), apiShutdownTimeout)
		defer cancel()
		_ = adminSrv.Shutdown(shutdownCtx)
		return srv.Shutdown(shutdownCtx)
	})

	if err := g.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// BuildPublicChain assembles the public middleware chain from configuration.
// main() and the wiring tests both build the chain here, so a test that drives it
// exercises exactly what production runs: the trusted-proxy list, the global and
// per-route limiters and the verified idempotency scope. now is the clock of the
// idempotency records (and, unless a test overrides it, the limiters).
// refusals, when set, audits the writes the chain refuses before routing (main passes newRefusalAudit;
// review AUD I-2); nil = none (the wiring tests about limits).
func BuildPublicChain(cfg config.AppConfig, logger *slog.Logger, store idempotency.Store, verifier authn.Verifier, now func() time.Time, refusals httpmw.Middleware) (httpmw.Middleware, error) {
	trustedProxies, err := httpmw.ParseTrustedProxies(cfg.HTTP.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("trusted proxies: %w", err)
	}
	effective := make([]string, len(trustedProxies))
	for i, p := range trustedProxies {
		effective[i] = p.String()
	}
	logger.Info("trusted proxies in effect (X-Forwarded-For is read only from these peers)",
		"trusted_proxies", effective, "env", cfg.Env)
	if len(trustedProxies) == 0 {
		logger.Warn("no trusted proxies: X-Forwarded-For is ignored, so behind a BFF all clients share one rate-limit bucket (set LEADKART_HTTP__TRUSTED_PROXIES; production refuses to start without a decision)")
	}
	secret, _, err := pseudonymSecret(cfg)
	if err != nil {
		return nil, err
	}
	if len(secret) == 0 {
		return nil, errors.New("rate limit: no server secret to key accounts with (set LEADKART_IDENTITY__LOCKOUT_KEY or LEADKART_JWT__SIGNING_KEY)")
	}
	return httpmw.Chain(ArgonClientContext(trustedProxies), httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:           logger,
		IdempotencyStore: store,
		Now:              now,
		IPRateLimit: httpmw.LimiterConfig{
			RatePerSecond: apiIPRatePerSecond,
			Burst:         APIIPRateBurst,
		},
		MemberRateLimit: httpmw.LimiterConfig{
			RatePerSecond: APIMemberRatePerSecond,
			Burst:         APIMemberRateBurst,
		},
		TrustedProxies:      trustedProxies,
		RouteRateLimits:     RouteRateLimits(cfg.RateLimit),
		AccountRateLimits:   AccountRateLimits(cfg.RateLimit),
		AccountKeyer:        httpmw.JSONEmailAccount(email.NewPseudonymizer(secret, accountLimitKeyLabel)),
		PersonLimitedRoutes: TokenLimitedRoutes,
		IdempotencyKeyer:    authn.IdempotencyCallerKeyer(verifier),
		IdempotencyOversize: answerOversized(documentsports.AnswerOversized, bulkimporthttp.AnswerOversized(bulkimporthttp.Paths(BulkRoutes()))),
		RouteBodyLimits:     map[string]int64{documentsports.UploadRoute: documentsports.UploadBodyLimit},
		ReplayFields:        ReplayFields(),
		MemberKey:           authn.MemberKey(verifier),
		RefusalAudit:        refusals,
	})), nil
}

// answerOversized is the first of the routes' own answers to an oversized body.
func answerOversized(answers ...idempotency.OversizeAnswer) idempotency.OversizeAnswer {
	return func(w http.ResponseWriter, r *http.Request) bool {
		return slices.ContainsFunc(answers, func(answer idempotency.OversizeAnswer) bool { return answer(w, r) })
	}
}
