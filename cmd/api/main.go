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
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"golang.org/x/sync/errgroup"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/ids"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/obs"
	"github.com/leadkart/leadkart-go/internal/common/openapi"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/refdata"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"

	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	inventorysellability "github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"

	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformquery "github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"

	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"

	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	tasksquery "github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"

	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsapp "github.com/leadkart/leadkart-go/internal/companysettings/app"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	importsapp "github.com/leadkart/leadkart-go/internal/imports/app"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"

	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersdecide "github.com/leadkart/leadkart-go/internal/orders/app/decide"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"

	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationsapp "github.com/leadkart/leadkart-go/internal/notifications/app"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	notificationsquery "github.com/leadkart/leadkart-go/internal/notifications/app/query"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationsports "github.com/leadkart/leadkart-go/internal/notifications/ports"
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
	apiIPRateBurst     = 60

	// Member rate-limit defaults — the general bucket of each signed-in member (owner decision 5,
	// 2026-12-08: "normal use never sees 429"). A Team page load is about a dozen calls and a bulk
	// flow ("Activate all" over several pages, an import's chunks) many more; 200 at once and 50 a
	// second refill keep every page and flow clear, while one address holding many member tokens
	// still meets the signed-in ceiling (httpmw.SignedInAddressMultiplier members' worth). The
	// per-route budgets of the credential routes stay where they bite brute force or a sweep.
	apiMemberRatePerSecond = 50.0
	apiMemberRateBurst     = 200
)

func main() {
	// Distroless container HEALTHCHECK probe — chainguard/static has no
	// shell + no wget/curl, so the binary itself becomes the probe per
	// chainguard's canonical "single-binary healthcheck" pattern
	// (chainguard.dev/unchained/minimal-container-images-best-practices).
	// Hits the admin listener's /alive endpoint (the public listener
	// never carries probes per audit-checklist.md §12).
	if len(os.Args) >= 2 && (os.Args[1] == "-healthcheck" || os.Args[1] == "--healthcheck") {
		if err := healthcheck(); err != nil {
			fmt.Fprintf(os.Stderr, "leadkart-api healthcheck: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := run(context.Background(), os.Stdout, os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "leadkart-api: %v\n", err)
		os.Exit(1)
	}
}

// healthcheckTimeout caps the probe HTTP call. K8s default liveness
// probe timeout is 1s; we give 3s to absorb slow GC pauses without
// false-failing under load.
const healthcheckTimeout = 3 * time.Second

// healthcheck probes the admin listener's /alive endpoint. Returns nil
// on HTTP 200, error otherwise. Reads LEADKART_LISTEN__ADMIN to discover
// where the admin listener is bound — same env var the runtime config
// loader consumes, so probe + listener can never disagree.
func healthcheck() error {
	addr := os.Getenv("LEADKART_LISTEN__ADMIN")
	if addr == "" {
		addr = ":9090"
	}
	if !strings.HasPrefix(addr, ":") {
		// Allow `9090` shorthand alongside `:9090` — some PaaS hosts
		// surface ports without the leading colon.
		addr = ":" + addr
	}
	url := "http://127.0.0.1" + addr + "/alive"

	ctx, cancel := context.WithTimeout(context.Background(), healthcheckTimeout)
	defer cancel()

	// Loopback-only target — host is hardcoded "127.0.0.1", only the
	// port is env-derived (LEADKART_LISTEN__ADMIN, default ":9090").
	// gosec's taint analysis can't see through the string concat that
	// the host literal pins to localhost. SSRF is impossible: an
	// attacker who controls LEADKART_LISTEN__ADMIN can at most redirect
	// the probe to a different loopback port in the same container,
	// which has no privilege impact (no other listeners are reachable).
	// Annotation lives on NewRequestWithContext (where url enters the
	// http.Request) AND on Do (where gosec re-checks the request).
	//nolint:gosec // G107: loopback-only host, env-derived port; not SSRF.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	//nolint:gosec // G107: loopback-only host (see NewRequestWithContext above).
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("get %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("get %s: status %d", url, resp.StatusCode)
	}
	return nil
}

// run is the testable entrypoint per Mat Ryer 2024 — main() resolves
// OS-level concerns (stdin/stdout/args/signals) and delegates here.
func run(ctx context.Context, stdout *os.File, _ []string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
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
	if err := pg.VerifyApplicationPrivileges(ctx, pool, pg.PrivilegeCheck{Production: cfg.Env == "production", Logger: logger}); err != nil {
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

	wiring, err := buildIdentityApp(pool, hybridCache, cfg, time.Now)
	if err != nil {
		return fmt.Errorf("build identity app: %w", err)
	}

	// Platform module wiring (ADR 0059 — Phase 2 Slice 1). Reuses the
	// same pool + transactor as Identity. Platform HTTP routes use
	// identity.authn middleware via the verifier + stamp validator
	// passed from Identity wiring.
	platformWiring := buildPlatformApp(pool, time.Now)

	// the imports module (the import log; the per-row kinds' ledger), built before the modules whose
	// workbook kinds land through it
	importsAppInstance := buildImportsApp(pool, time.Now)
	imports := importDeps{Ledger: importLedger(importsAppInstance), Budget: wiring.BulkImport}

	// Inventory module wiring (ADR 0061 — Phase 2 Slice 1). Same
	// pool + transactor + middleware story as Platform.
	inventoryAppInstance := buildInventoryApp(pool, hybridCache, imports)

	// CRM module wiring (ADR 0060 — Phase 2 Slice 1). Same pattern as
	// Platform: shares the pool + transactor; HTTP routes gate on
	// identity.authn via the shared verifier + stamp validator.
	crmWiring := buildCrmApp(pool, time.Now)

	// Tasks module wiring (Phase C.2 — BRD §6.8). Same pattern as CRM.
	tasksAppInstance := buildTasksApp(pool, time.Now)

	// Dispatch module wiring (ADR 0063 — BRD §6.6). HTTP read + status
	// transitions; the OrderPacked subscriber lives in cmd/worker.
	dispatchAppInstance := buildDispatchApp(pool, time.Now)
	companySettingsAppInstance := buildCompanySettingsApp(pool, time.Now)

	// Orders module wiring (ADR 0063 — BRD §6.4). Quote→order lifecycle +
	// gapless FY invoice numbering; saga subscribers live in cmd/worker.
	ordersAppInstance := buildOrdersApp(pool, time.Now, imports)
	notificationsAppInstance := buildNotificationsApp(pool, time.Now)
	purchaseAppInstance := buildPurchaseApp(pool, time.Now, imports)

	// the Import inbox's retry lands through every per-row kind's own handler, so it is wired once they
	// are all built
	importsAppInstance = withInboxRetry(pool, time.Now, importsAppInstance, bridges.ImportHandlers{
		Suppliers:        purchaseAppInstance.Commands.ImportSuppliers,
		Products:         inventoryAppInstance.Commands.ImportProducts,
		Batches:          inventoryAppInstance.Commands.ImportBatches,
		CustomerAccounts: ordersAppInstance.Commands.ImportCustomerAccounts,
		OpeningBills:     ordersAppInstance.Commands.ImportOpeningBills,
	})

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
	mwChain, err := buildPublicChain(cfg, logger, idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now)
	if err != nil {
		return err
	}
	publicHandler := otelhttp.NewHandler(
		mwChain(newServer(logger, wiring.App, platformWiring.App, inventoryAppInstance, crmWiring.App, tasksAppInstance, dispatchAppInstance, ordersAppInstance, notificationsAppInstance, companySettingsAppInstance, wiring.Issuer, wiring.StampValidator,
			withScopeAccessRecorder(newScopeAccessRecorder(audit.NewWriter(pool, logger, time.Now), logger, otel.Meter("leadkart/platform"))),
			withHome(buildHomeApp(pool, time.Now)),
			withPurchase(purchaseAppInstance),
			withImports(importsAppInstance))),
		"leadkart-api",
	)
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

// buildPublicChain assembles the public middleware chain from configuration.
// main() and the wiring tests both build the chain here, so a test that drives it
// exercises exactly what production runs: the trusted-proxy list, the global and
// per-route limiters and the verified idempotency scope. now is the clock of the
// idempotency records (and, unless a test overrides it, the limiters).
func buildPublicChain(cfg config.AppConfig, logger *slog.Logger, store idempotency.Store, verifier authn.Verifier, now func() time.Time) (httpmw.Middleware, error) {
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
	return httpmw.Chain(argonClientContext(trustedProxies), httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:           logger,
		IdempotencyStore: store,
		Now:              now,
		IPRateLimit: httpmw.LimiterConfig{
			RatePerSecond: apiIPRatePerSecond,
			Burst:         apiIPRateBurst,
		},
		MemberRateLimit: httpmw.LimiterConfig{
			RatePerSecond: apiMemberRatePerSecond,
			Burst:         apiMemberRateBurst,
		},
		TrustedProxies:      trustedProxies,
		RouteRateLimits:     routeRateLimits(cfg.RateLimit),
		AccountRateLimits:   accountRateLimits(cfg.RateLimit),
		AccountKeyer:        httpmw.JSONEmailAccount(email.NewPseudonymizer(secret, accountLimitKeyLabel)),
		PersonLimitedRoutes: tokenLimitedRoutes,
		IdempotencyKeyer:    authn.IdempotencyCallerKeyer(verifier),
		IdempotencyOversize: bulkimport.AnswerOversized,
		MemberKey:           authn.MemberKey(verifier),
	})), nil
}

// tokenLimitedRoutes are the credential routes whose handler limits them per person, and no
// per-address limiter counts: refresh per session (the family its token belongs to), and the
// company choice per person (the verified company-choice token names them; ADR 0079). See
// [newTokenAttemptLimiters]. The company switch is not one of them: it is signed in, so the
// global limiter keys it by member, and its handler spends the company_choice budget on top
// (review T7 M2).
var tokenLimitedRoutes = []string{
	"POST /api/v1/auth/refresh",
	"POST /api/v1/auth/login/companies",
	"POST /api/v1/auth/login/company",
}

// accountLimitKeyLabel domain-separates the sign-in limit's account stand-ins from the
// phantom counter's under the same server secret.
const accountLimitKeyLabel = "leadkart/rate-limit/account/v1"

// pseudonymSecret is the server secret of the email stand-ins (ADR 0068 D12): the
// phantom failed-login rows and the account key of the sign-in limit. It is
// LEADKART_IDENTITY__LOCKOUT_KEY; outside production an unset key falls back to the
// JWT signing key (fromSigningKey reports it; production requires the dedicated key).
func pseudonymSecret(cfg config.AppConfig) (secret []byte, fromSigningKey bool, err error) {
	key, err := cfg.Identity.LockoutKeyBytes()
	if err != nil {
		return nil, false, err
	}
	if key != nil {
		return key, false, nil
	}
	return []byte(cfg.JWT.SigningKey), true, nil
}

// argonClientContext names the caller (the forwarded client, IPv6 per /64) in the
// request context: the refresh grace replay binds a consumed token to it
// (argon2.ClientFrom). The Argon2 gate does NOT bound work by it any more; it bounds
// work per person (owner decision 2026-11-29, ADR 0068 D12 note).
func argonClientContext(trusted []netip.Prefix) httpmw.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(argon2.WithClient(r.Context(), httpmw.ClientKey(r, trusted))))
		})
	}
}

// routeRateLimits maps the per-route, per-address settings onto the exact "METHOD /path"
// patterns the host registers (TestRouteRateLimits_KeysAreRegisteredRoutes pins
// each key to a real route, so a renamed path cannot silently lose its limit).
// The credential routes are not here: they are limited per person
// ([accountRateLimits], [tokenLimitedRoutes]), and the admin password reset per
// acting person in its handler ([tokenAttemptLimiters]).
func routeRateLimits(rl config.RateLimitConfig) httpmw.RouteRateLimits {
	return httpmw.RouteRateLimits{
		"POST /api/v1/tenants": perSecond(rl.TenantRegistration),
	}
}

// tokenAttemptLimiters are the per-session (per-person key) refresh budget and the
// per-acting-person admin password-reset, email-change, add-member (ADR 0078) and bulk-activation
// (ADR 0079) budgets the handlers spend, and the per-person company-choice budget (ADR 0079) the
// two company-choice routes and the company switch share, and the per-COMPANY bulk import budget every
// bulk route spends (one instance, shared by every kind).
type tokenAttemptLimiters struct {
	refresh, adminPasswordReset, emailChange, createUser, userActivation, companyChoice, bulkImport *httpmw.KeyedLimiter
}

func newTokenAttemptLimiters(rl config.RateLimitConfig) tokenAttemptLimiters {
	defaults := config.Defaults().RateLimit
	orDefault := func(l, d config.RouteLimit) config.RouteLimit {
		if l.Burst == 0 { // partial test configs; Validate guarantees it in production
			return d
		}
		return l
	}
	return tokenAttemptLimiters{
		refresh:            httpmw.NewKeyedLimiter(perSecond(orDefault(rl.Refresh, defaults.Refresh))),
		adminPasswordReset: httpmw.NewKeyedLimiter(perSecond(orDefault(rl.AdminPasswordReset, defaults.AdminPasswordReset))),
		emailChange:        httpmw.NewKeyedLimiter(perSecond(orDefault(rl.EmailChange, defaults.EmailChange))),
		createUser:         httpmw.NewKeyedLimiter(perSecond(orDefault(rl.CreateUser, defaults.CreateUser))),
		userActivation:     httpmw.NewKeyedLimiter(perSecond(orDefault(rl.UserActivation, defaults.UserActivation))),
		companyChoice:      httpmw.NewKeyedLimiter(perSecond(orDefault(rl.CompanyChoice, defaults.CompanyChoice))),
		bulkImport:         httpmw.NewKeyedLimiter(perSecond(orDefault(rl.BulkImport, defaults.BulkImport))),
	}
}

// accountRateLimits are the per-person buckets of the credential routes whose body
// names an account by email (owner decision 2026-11-29, ADR 0068 D11 addendum 2): one
// limit per person from every address together, and no per-address limit.
func accountRateLimits(rl config.RateLimitConfig) httpmw.AccountRateLimits {
	return httpmw.AccountRateLimits{
		"POST /api/v1/auth/login": perSecond(rl.Login),
	}
}

func perSecond(l config.RouteLimit) httpmw.LimiterConfig {
	return httpmw.LimiterConfig{RatePerSecond: l.PerMinute / 60, Burst: l.Burst}
}

// newServer builds the public HTTP handler tree per Mat Ryer 2024.
//
// Carries business endpoints ONLY. Probes (/alive, /ready, /health) +
// pprof live on the admin listener (see [obs.NewAdminServer]).
//
// All dependencies arrive pre-built — main() owns wiring, this owns
// route registration. Tests construct identityApp with fakes + pass
// it directly.
//
// verifier + validator gate authenticated routes. Both must be non-nil
// for the auth-route block to register; the test that only asserts
// probe-route absence on the public mux passes (nil, nil).
func newServer(
	log *slog.Logger,
	identityApp app.Application,
	platformApp platformapp.Application,
	inventoryAppInstance inventoryapp.Application,
	crmApp crmapp.Application,
	tasksApp tasksapp.Application,
	dispatchApp dispatchapp.Application,
	ordersApp ordersapp.Application,
	notificationsApp notificationsapp.Application,
	companySettingsApp companysettingsapp.Application,
	verifier authn.Verifier,
	validator authn.StampValidator,
	opts ...serverOption,
) http.Handler {
	var cfg serverConfig
	for _, o := range opts {
		o(&cfg)
	}
	mux := http.NewServeMux()
	addRootHelpers(mux)
	ports.AddRoutes(mux, log, identityApp, verifier, validator)
	platformports.AddRoutes(mux, log, platformApp, verifier, validator)
	inventoryports.AddRoutes(mux, log, inventoryAppInstance, verifier, validator)
	crmports.AddRoutes(mux, log, crmApp, verifier, validator)
	tasksports.AddRoutes(mux, log, tasksApp, verifier, validator)
	dispatchports.AddRoutes(mux, log, dispatchApp, verifier, validator)
	ordersports.AddRoutes(mux, log, ordersApp, verifier, validator)
	notificationsports.AddRoutes(mux, log, notificationsApp, verifier, validator)
	companysettingsports.AddRoutes(mux, log, companySettingsApp, verifier, validator)
	if cfg.purchase != nil {
		purchaseports.AddRoutes(mux, log, *cfg.purchase, verifier, validator)
	}
	if cfg.imports != nil {
		importsports.AddRoutes(mux, log, *cfg.imports, verifier, validator)
	}
	if cfg.home != nil {
		homeports.AddRoutes(mux, log, cfg.home.handler, cfg.home.team, cfg.home.approvals, ordersports.TargetReach, verifier, validator)
	}
	if verifier == nil {
		return mux
	}
	// ADR 0039 per-request scope selection (ADR 0068 D7): the single place
	// X-Tenant-Id is read, wrapping the whole mux.
	// Every actor knows LeadKart's own tenant id, read from the database (G2p).
	// Every request an operator runs in a company that is not theirs is recorded (ADR 0076 P4).
	var scopeOpts []authn.TenantScopeOption
	if cfg.scopeAccess != nil {
		scopeOpts = append(scopeOpts, authn.WithScopeAccessRecorder(cfg.scopeAccess))
	}
	return authn.PlatformTenant(ports.NewPlatformTenantResolver(log, identityApp))(
		authn.TenantScope(ports.NewTenantScopeResolver(identityApp).Lookup, log, scopeOpts...)(mux))
}

type serverConfig struct {
	scopeAccess authn.ScopeAccessRecorder
	home        *homeWiring
	purchase    *purchaseapp.Application
	imports     *importsapp.Application
}

// serverOption configures newServer; tests that build the tree without a database pass none.
type serverOption func(*serverConfig)

// withHome serves the Home summary (web contract A-1).
func withHome(h homeWiring) serverOption {
	return func(c *serverConfig) { c.home = &h }
}

// withPurchase serves the Purchase module (suppliers, orders, goods in, bills, payments, packing
// material, job work). An option, like the Home, so the many test servers that build the tree without
// it stay as they are.
func withPurchase(a purchaseapp.Application) serverOption {
	return func(c *serverConfig) { c.purchase = &a }
}

// withImports serves the import log (GET /api/v1/imports, ADR 0080). An option, like Purchase, so the
// test servers that build the tree without it stay as they are.
func withImports(a importsapp.Application) serverOption {
	return func(c *serverConfig) { c.imports = &a }
}

// withScopeAccessRecorder installs the platform-access trail on the operator scope (ADR 0076 P4).
func withScopeAccessRecorder(rec authn.ScopeAccessRecorder) serverOption {
	return func(c *serverConfig) { c.scopeAccess = rec }
}

// addRootHelpers registers humane handlers for the cross-cutting URLs
// every browser + tooling client hits unprompted (root + favicon + spec
// + docs UI). Not domain-owned — lives in the composition root per
// Mat Ryer "the host owns URL structure decisions" canon.
//
//   - GET /              → 302 redirect to /docs (Scalar UI is the
//     discoverable entrypoint for humans + AI)
//   - GET /favicon.ico   → 204 No Content (Stripe / Auth0 convention —
//     browsers stop asking after the first 204)
//   - GET /openapi.yaml  → embedded OpenAPI 3.1 spec (ADR 0046)
//   - GET /docs          → Scalar UI HTML page (renders the spec)
//   - GET /docs/         → same handler (trailing-slash tolerance)
func addRootHelpers(mux *http.ServeMux) {
	mux.Handle("GET /{$}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs", http.StatusFound)
	}))
	mux.Handle("GET /favicon.ico", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.Handle("GET /openapi.yaml", openapi.SpecHandler())
	mux.Handle("GET /docs", openapi.ScalarHandler())
	mux.Handle("GET /docs/", openapi.ScalarHandler())
}

// identityWiring groups the Identity composition outputs that main()
// threads into the HTTP server (validator, app, issuer) AND the
// subscriber router (families repo + cache for invalidation hookup
// landing in the next commit).
//
// Returned from [buildIdentityApp] so test fixtures + production share
// the same construction path; tests substitute miniredis-backed
// HybridCache to exercise the full stack.
type identityWiring struct {
	App            app.Application
	Issuer         *jwt.Issuer
	StampCache     *adapters.SecurityStampCache
	StampValidator *adapters.SecurityStampValidator
	Families       *adapters.RefreshTokenFamilyRepository
	Persons        *adapters.PersonRepository
	// BulkImport is the per-company bulk import budget every bulk route spends (one instance, shared by
	// every kind; the per-row kinds outside Identity take it from here).
	BulkImport bulkimport.Limiter
	// ArgonGate bounds concurrent Argon2id work for every command that hashes or
	// verifies a password (exposed so a wiring test can saturate it).
	ArgonGate *argon2.Gate
}

// ----- Identity wiring -------------------------------------------------------

// buildIdentityApp wires the Identity Application from a pgxpool +
// HybridCache + config + clock. Extracted from run() so tests construct
// an Application backed by a testcontainers pool + miniredis without
// going through the env-var config path.
//
// Returns an [identityWiring] carrying every output the composition
// root needs: Application (HTTP handler graph), Issuer (Verifier for
// the authn middleware), StampCache + StampValidator (route freshness
// gate + subscriber-side invalidation), Families (subscriber
// dependency).
func buildIdentityApp(pool *pgxpool.Pool, hybridCache *cache.HybridCache, cfg config.AppConfig, now func() time.Time) (identityWiring, error) {
	tx := pg.NewTransactor(pool)
	tenants := adapters.NewTenantRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)
	reportingHistory := adapters.NewReportingHistoryPG(pool, tx)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	preferences := adapters.NewPreferenceRepository(pool, tx)
	roles := adapters.NewRoleRepository(pool, tx)
	roleHierarchyEdges := adapters.NewRoleHierarchyEdgeRepository(pool, tx)
	permissionRequests := adapters.NewPermissionRequestRepository(pool, tx)
	memberHandovers := adapters.NewMemberHandoverPG(pool, tx)
	authRouter := adapters.NewAuthRouterPG(pool, tx)
	authorityLock := adapters.NewAuthorityLockPG()                                                         // ADR 0069: per-tenant lock for every authority-changing command
	personChangeGuard := command.NewPersonChangeGuard(tx, authorityLock, memberships, roles, persons, now) // last-owner guard for person-level changes
	permResolver := permissions.NewResolver(memberships, roles, time.Now)
	// Admin-managed sign-in (ADR 0078): the email-change request workflow; a leaver's pending
	// request is cancelled in the deactivation's transaction.
	emailChangeRequests := adapters.NewEmailChangeRequestRepository(pool, tx)
	emailChanges := command.NewEmailChangeRequestHandlers(personChangeGuard, tx, authorityLock, memberships, roles, persons, families, emailChangeRequests, now,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) })
	// One mark-as-left handler decides a hand-over and answers its preview, by the same rules (ADR 0077).
	markMemberLeft := command.NewMarkMemberLeftHandler(tx, authorityLock, memberships, roles, persons, emailChanges.Leavers, now).WithHandover(command.HandoverDeps{
		Requests: permissionRequests, Store: memberHandovers, NewID: func() string { return ids.NewV7().String() },
		Transfer: command.NewTransferReportsHandler(tx, authorityLock, memberships, roles, persons, reportingHistory, now, func() string { return ids.NewV7().String() }),
		Team:     newProductionHierarchyReader(tx),
	})
	retryHandover := command.NewRetryHandoverHandler(tx, authorityLock, memberships, roles, persons, memberHandovers, memberHandovers,
		adapters.NewOutboxEnqueuer(), now, func() string { return ids.NewV7().String() })

	// Read-side adapters per ADR 00xx boundary discipline (app/query/
	// depends on the interface; concrete sqlc-aware impl lives in
	// adapters/). [audit.Reader] is declared in internal/common/audit/
	// next to its writer counterpart.
	var auditReader audit.Reader = adapters.NewAuditReaderPG(pool, tx)
	actorDirectory := adapters.NewActorDirectoryPG(pool, tx) // names the people behind audit rows (C4-2)
	companyDirectory := adapters.NewCompanyDirectoryPG(pool) // names the companies platform rows point at (RW3-1)
	var searchIndex query.SearchIndex = adapters.NewSearchIndexPG(pool, tx)
	var statsReader query.PlatformStatsReader = adapters.NewPlatformStatsReaderPG(pool, tx)

	stampCache := adapters.NewSecurityStampCache(hybridCache, persons)
	// A committed write that rotates a stamp evicts the cached one right after the
	// commit, in this process: the old access token stops working at once instead
	// of up to the 30 s TTL (the cache is the shared L2, so every instance sees it).
	persons.WithStampEvictor(stampCache)
	// A stamp eviction that fails after the commit is counted and logged (rate-limited),
	// not swallowed: until the cache expires the old access token still works.
	persons.WithEvictionTelemetry(slog.Default(), otel.Meter("leadkart/identity"))
	// One impersonation session store serves the session commands AND the request
	// gate (ADR 0069 D2): an impersonation token is live only while its session is.
	// v0.2 ships in-memory (single-process / integration-test fit); production
	// multi-replica drops in a Redis-backed implementation behind the same
	// [impersonation.Store] interface - composition root change only.
	impersonationStore := adapters.NewImpersonationInMemoryStore(now)
	stampValidator := adapters.NewSecurityStampValidator(stampCache).WithImpersonationSessions(impersonationStore)

	previous := make([]jwt.SigningKey, len(cfg.JWT.PreviousKeys))
	for i, p := range cfg.JWT.PreviousKeys {
		previous[i] = jwt.SigningKey{KeyID: p.KeyID, Secret: []byte(p.SigningKey)}
	}
	issuer, err := jwt.NewIssuer(jwt.SigningKey{
		KeyID:  cfg.JWT.KeyID,
		Secret: []byte(cfg.JWT.SigningKey),
	}, previous, now)
	if err != nil {
		return identityWiring{}, fmt.Errorf("jwt issuer: %w", err)
	}

	// The refresh successor is derived, not stored: HMAC under a key derived from
	// the JWT signing secret (ADR 0068 D10). Nothing new to provision.
	successorKey, err := refreshmint.DeriveSuccessorKey([]byte(cfg.JWT.SigningKey))
	if err != nil {
		return identityWiring{}, fmt.Errorf("derive refresh successor key: %w", err)
	}

	dummyHash, err := argon2.Hash("dummy-for-timing-flatten")
	if err != nil {
		return identityWiring{}, fmt.Errorf("dummy hash: %w", err)
	}

	// Breach checker: offline list seeded with HIBP top-N weakest
	// passwords. Production swap to k-anonymity API per
	// `security.md` "Password breach check" is a one-line
	// constructor change — all consumers depend on the
	// [passwordpolicy.Checker] interface, not the concrete impl.
	breachChecker := adapters.NewOfflinePasswordList()

	// LeadKart sends no email (ADR 0078, superseding the email flows of ADR 0057): an
	// admin resets a forgotten password and changes a sign-in email, and the member
	// learns of it in their inbox (the notifications worker). No email.Gateway is wired.

	// Aggregate-ID factories per the Pure Domain refactor (ADR 0047 +
	// Khorikov §8). Handlers depend on `func() <T>.ID` injected at
	// composition; production wires UUIDv7 via the `ids` package, tests
	// pin deterministic counters. Function-type (not interface) per the
	// Go stdlib pattern (http.HandlerFunc, sort.Slice less-func) and
	// mirrors our `now func() time.Time` injection.
	newTenantID := func() tenant.ID { return tenant.ID(ids.NewV7().String()) }
	newPersonID := func() person.ID { return person.ID(ids.NewV7().String()) }
	newMembershipID := func() membership.ID { return membership.ID(ids.NewV7().String()) }
	newFamilyID := func() refreshtoken.FamilyID { return refreshtoken.FamilyID(ids.NewV7().String()) }
	newPermissionRequestID := func() permissionrequest.ID { return permissionrequest.ID(ids.NewV7().String()) }
	newOverrideID := ids.NewV7
	newRoleID := func() role.ID { return role.ID(ids.NewV7().String()) }
	newRoleHierarchyEdgeID := func() rolehierarchy.ID { return rolehierarchy.ID(ids.NewV7().String()) }

	// Every command that hashes or verifies a password runs under ONE gate: the
	// process-wide bound on concurrent Argon2id work (ADR 0068 D12).
	argonCfg := cfg.Argon2
	if argonCfg.MaxConcurrent == 0 {
		argonCfg = config.Defaults().Argon2 // partial test configs; Validate guarantees it in production
	}
	argonGate := argon2.NewGate(argonCfg.MaxConcurrent, argonCfg.QueueTimeout,
		argon2.WithPerPerson(argonCfg.MaxPerPerson), argon2.WithReserved(argonCfg.ReservedAuthenticated),
		argon2.WithMeter(otel.Meter("leadkart/identity")))
	changePasswordLimit := cfg.RateLimit.ChangePassword
	if changePasswordLimit.Burst == 0 {
		changePasswordLimit = config.Defaults().RateLimit.ChangePassword
	}
	changePasswordAttempts := httpmw.NewKeyedLimiter(httpmw.LimiterConfig{
		RatePerSecond: changePasswordLimit.PerMinute / 60,
		Burst:         changePasswordLimit.Burst,
	})
	// The phantom counter's key derives from the server secret (the JWT signing
	// key), so no plain or unsalted-hashed address of a non-user is ever stored.
	// A dedicated key (LEADKART_IDENTITY__LOCKOUT_KEY) so that rotating the JWT signing
	// key does not reset the phantom counters while real accounts stay locked. Outside
	// production an unset key falls back to the signing key, with a WARN.
	lockoutKey, fromSigningKey, err := pseudonymSecret(cfg)
	if err != nil {
		return identityWiring{}, err
	}
	if fromSigningKey {
		slog.Warn("LEADKART_IDENTITY__LOCKOUT_KEY is not set: the phantom lockout key is derived from the JWT signing key, so a signing-key rotation resets the phantom counters while real accounts stay locked (a short 423-vs-401 oracle). Required in production.")
	}
	phantomLockout := adapters.NewPhantomLockoutRepository(pool, tx, lockoutKey)
	tokenAttempts := newTokenAttemptLimiters(cfg.RateLimit)
	login := command.NewLoginHandler(authRouter, families, tenants, persons, permResolver, issuer, now, cfg.Refresh.AbsoluteTTL, cfg.Refresh.SlidingTTL, dummyHash, newFamilyID, phantomLockout, tx).WithArgonGate(argonGate)

	return identityWiring{
		ArgonGate:      argonGate,
		BulkImport:     tokenAttempts.bulkImport,
		Issuer:         issuer,
		StampCache:     stampCache,
		StampValidator: stampValidator,
		Families:       families,
		Persons:        persons,
		App: app.Application{
			Commands: app.Commands{
				RegisterTenant: command.NewRegisterTenantHandler(tx, tenants, persons, memberships, roles, families, now, newTenantID, newPersonID, newMembershipID).WithArgonGate(argonGate).WithBreachChecker(breachChecker).
					WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				Login:         login,
				ChooseCompany: login.NewChooseCompany(tokenAttempts.companyChoice),
				// ADR 0079: a signed-in person moves their one session to another company, on the
				// same per-person company_choice budget.
				SwitchCompany:     login.NewSwitchCompany(tokenAttempts.companyChoice),
				Refresh:           command.NewRefreshHandler(families, persons, memberships, tenants, permResolver, issuer, tokenAttempts.refresh, now, cfg.Refresh.AbsoluteTTL, cfg.Refresh.SlidingTTL, cfg.Refresh.GraceWindow, successorKey),
				Logout:            command.NewLogoutHandler(families, persons, tx, now),
				SavePreferences:   command.NewSavePreferencesHandler(preferences, now),
				ChangePassword:    command.NewChangePasswordHandler(persons, families, tenants, tx, breachChecker, changePasswordAttempts, now).WithArgonGate(argonGate),
				RevokeSession:     command.NewRevokeSessionHandler(families, persons, tx, now),
				RevokeAllSessions: command.NewRevokeAllSessionsHandler(families, persons, tx, now),

				UpdateTenantProfile:            command.NewUpdateTenantProfileHandler(tenants, now),
				UpdateTenantStatutory:          command.NewUpdateTenantStatutoryHandler(tenants, now),
				UpdateTenantAdminContact:       command.NewUpdateTenantAdminContactHandler(tenants, now),
				UpdateTenantSettings:           command.NewUpdateTenantSettingsHandler(tenants, now),
				UpdateTenantDisplayPreferences: command.NewUpdateTenantDisplayPreferencesHandler(tenants, now),
				SuspendTenant:                  command.NewSuspendTenantHandler(tenants, memberships, now),
				ActivateTenant:                 command.NewActivateTenantHandler(tenants, now),

				UpdateUserProfile: command.NewUpdateUserProfileHandler(tx, authorityLock, memberships, roles, persons, now),
				SwitchOffUser:     command.NewSwitchOffUserHandler(tx, authorityLock, memberships, roles, persons, emailChanges.Leavers, now),
				MarkMemberLeft:    markMemberLeft,
				RetryHandover:     retryHandover,
				// A reactivation issues a fresh temporary password, on the reset budget (ADR 0078, RR2-C1;
				// the budget is required, re-review 3 N5).
				ReactivateUser: command.NewReactivateUserHandler(tx, authorityLock, memberships, roles, persons, families, tenants, tokenAttempts.adminPasswordReset, now).
					WithArgonGate(argonGate).WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				// ADR 0079: switched-off members back in bulk, one attempt a call on its own budget.
				ActivateUsers: command.NewActivateUsersHandler(tx, authorityLock, memberships, roles, persons, families, tenants, tokenAttempts.userActivation, now).
					WithArgonGate(argonGate).WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				AssignUserRole:                 command.NewAssignUserRoleHandler(tx, authorityLock, memberships, roles, persons, emailChanges.Rerouter, now),
				RevokeUserRole:                 command.NewRevokeUserRoleHandler(tx, authorityLock, memberships, roles, persons, now),
				ReplaceUserPermissionOverrides: command.NewReplaceUserPermissionOverridesHandler(tx, authorityLock, memberships, roles, persons, now),
				AssignUserManager:              command.NewAssignUserManagerHandler(tx, authorityLock, memberships, roles, persons, reportingHistory, now),
				RemoveUserManager:              command.NewRemoveUserManagerHandler(tx, authorityLock, memberships, roles, persons, reportingHistory, now),
				TransferReports:                command.NewTransferReportsHandler(tx, authorityLock, memberships, roles, persons, reportingHistory, now, func() string { return ids.NewV7().String() }),
				// A returning person's credential becomes this company's initial password (ADR 0078, RR-C1).
				CreateUser: command.NewCreateUserHandler(tx, persons, memberships, tenants, families, tokenAttempts.createUser, now, newPersonID, newMembershipID).WithAuthority(authorityLock, roles).WithReportingHistory(reportingHistory).WithArgonGate(argonGate).WithBreachChecker(breachChecker).
					WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),

				ImportMembers: command.NewImportMembersHandler(tx, persons, memberships, roles, reportingHistory, authorityLock,
					adapters.NewOutboxEnqueuer(), tokenAttempts.bulkImport, now, newPersonID, newMembershipID, ids.NewV7),

				CreateRole:             command.NewCreateRoleHandler(tx, authorityLock, memberships, roles, persons, roleHierarchyEdges, now, newRoleID, newRoleHierarchyEdgeID),
				UpdateRole:             command.NewUpdateRoleHandler(tx, authorityLock, memberships, roles, persons, now),
				DeactivateRole:         command.NewDeactivateRoleHandler(tx, authorityLock, memberships, roles, persons, now),
				ReactivateRole:         command.NewReactivateRoleHandler(tx, authorityLock, memberships, roles, persons, now),
				ReplaceRolePermissions: command.NewReplaceRolePermissionsHandler(tx, authorityLock, memberships, roles, persons, now),
				GrantRolePermission:    command.NewGrantRolePermissionHandler(tx, authorityLock, memberships, roles, persons, now),
				RevokeRolePermission:   command.NewRevokeRolePermissionHandler(tx, authorityLock, memberships, roles, persons, now),
				SetRoleParent:          command.NewSetRoleParentHandler(tx, authorityLock, memberships, roles, persons, roleHierarchyEdges, now, newRoleHierarchyEdgeID), // ADR 0058

				GlobalSuspendPerson:        command.NewGlobalSuspendPersonHandler(personChangeGuard, persons, now),
				LiftPersonGlobalSuspension: command.NewLiftPersonGlobalSuspensionHandler(persons, now),
				UpdatePersonProfile:        command.NewUpdatePersonProfileHandler(persons, now),

				CreateImpersonationSession: command.NewCreateImpersonationSessionHandler(impersonationStore, tenants, issuer, now),
				EndImpersonationSession:    command.NewEndImpersonationSessionHandler(impersonationStore),

				// Permission-elevation approval workflow (ADR 0055).
				RequestPermissionElevation: command.NewRequestPermissionElevationHandler(permissionRequests, memberships, now, newPermissionRequestID),
				ApprovePermissionRequest:   command.NewApprovePermissionRequestHandler(tx, authorityLock, permissionRequests, memberships, roles, persons, now, newOverrideID),
				DenyPermissionRequest:      command.NewDenyPermissionRequestHandler(tx, authorityLock, permissionRequests, memberships, roles, persons, now),
				CancelPermissionRequest:    command.NewCancelPermissionRequestHandler(tx, authorityLock, permissionRequests, now),

				AuthorizePermissionRequestView:  command.NewAuthorizePermissionRequestViewHandler(tx, permissionRequests, memberships, roles, persons, now),
				ListDecidablePermissionRequests: command.NewListDecidablePermissionRequestsHandler(tx, permissionRequests, memberships, roles, persons, now),

				// Admin-managed sign-in (ADR 0078).
				// The reset and email-change budgets are per acting person; the temporary
				// password lives cfg.Identity.TemporaryPasswordTTL.
				AdminResetPassword: command.NewAdminResetPasswordHandler(personChangeGuard, persons, families, tenants, tokenAttempts.adminPasswordReset, now).
					WithArgonGate(argonGate).
					WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				PlatformResetPassword: command.NewPlatformResetPasswordHandler(personChangeGuard, memberships, persons, families, tenants, tokenAttempts.adminPasswordReset, now).
					WithArgonGate(argonGate).
					WithTemporaryPasswordTTL(cfg.Identity.TemporaryPasswordTTL),
				ChangeUserEmail:                  command.NewChangeUserEmailHandler(personChangeGuard, persons, families, emailChangeRequests, tokenAttempts.emailChange, now),
				ChangePersonEmail:                command.NewChangePersonEmailHandler(personChangeGuard, memberships, persons, families, emailChangeRequests, tokenAttempts.emailChange, now),
				CreateEmailChangeRequest:         emailChanges.NewCreate(tokenAttempts.emailChange),
				CancelEmailChangeRequest:         emailChanges.Cancel,
				DecideEmailChangeRequest:         emailChanges.Decide,
				StaffDecideEmailChangeRequest:    emailChanges.DecideAsStaff,
				ListDecidableEmailChangeRequests: emailChanges.ListDecidable,
				AuthorizeEmailChangeRequestView:  emailChanges.Authorize,
			},
			Queries: app.Queries{
				ListSessions:   query.NewListSessionsHandler(families),
				CompanyChoices: query.NewCompanyChoicesHandler(issuer, authRouter, tokenAttempts.companyChoice),
				GetMyCompanies: query.NewGetMyCompaniesHandler(authRouter),
				GetPreferences: query.NewGetPreferencesHandler(preferences),
				GetCapabilities: query.NewCachedGetCapabilitiesHandler(
					query.NewGetCapabilitiesHandler(persons, memberships, roles),
					hybridCache,
					memberships,
				),
				GetOwnPasswordPolicy:      query.NewGetOwnPasswordPolicyHandler(tenants),
				GetTenant:                 query.NewGetTenantHandler(tenants),
				GetTenantBySlug:           query.NewGetTenantBySlugHandler(tenants),
				GetUser:                   query.NewGetUserHandler(memberships, persons),
				GetUserOverrides:          query.NewGetUserOverridesHandler(memberships, roles, persons, now),
				GetReportingHistory:       query.NewGetReportingHistoryHandler(memberships, reportingHistory),
				GetHandover:               query.NewGetHandoverHandler(memberHandovers, now),
				GetHandovers:              query.NewGetHandoversHandler(memberHandovers, now),
				HandoverPreview:           query.NewHandoverPreviewHandler(markMemberLeft, permissionRequests),
				ResolveMemberNames:        query.NewResolveMemberNamesHandler(adapters.NewMemberNamesPG(pool, tx)),
				SearchMembers:             query.NewSearchMembersHandler(adapters.NewMemberSearchPG(pool, tx), newProductionHierarchyReader(tx)),
				ListUsers:                 query.NewListUsersHandler(memberships, persons),
				ListUsersPaged:            query.NewListUsersPagedHandler(memberships, persons),
				CountUsersByStatus:        query.NewCountUsersByStatusHandler(memberships),
				GetRole:                   query.NewGetRoleHandler(roles, roleHierarchyEdges),
				ListRoles:                 query.NewListRolesHandler(roles, roleHierarchyEdges),
				CountRoleHolders:          query.NewCountRoleHoldersHandler(adapters.NewRoleHoldersPG(pool, tx)),
				GetPerson:                 query.NewGetPersonHandler(persons),
				GetPersonByEmail:          query.NewGetPersonByEmailHandler(persons),
				ListPersonMemberships:     query.NewListPersonMembershipsHandler(memberships, persons, query.WithCompanies(companyDirectory)),
				ListTenantsPage:           query.NewListTenantsPageHandler(tenants),
				ListImpersonationSessions: query.NewListImpersonationSessionsHandler(impersonationStore, tenants),
				PlatformStats: query.NewCachedPlatformStatsHandler(
					query.NewPlatformStatsHandler(statsReader),
					hybridCache,
				),
				Search: query.NewCachedSearchHandler(
					query.NewSearchHandler(searchIndex),
					hybridCache,
				),
				ListAuditEventsByTenant: query.NewListAuditEventsByTenantHandler(auditReader, query.WithActors(actorDirectory)),
				ListPlatformAccess:      query.NewListPlatformAccessHandler(auditReader, query.WithActors(actorDirectory), query.WithCompanies(companyDirectory)),
				ListAuditEventsByUser:   query.NewListAuditEventsByUserHandler(auditReader, query.WithActors(actorDirectory)),

				// Permission-elevation approval workflow (ADR 0055).
				GetPermissionRequest:     query.NewGetPermissionRequestHandler(permissionRequests),
				ListMyPermissionRequests: query.NewListMyPermissionRequestsHandler(permissionRequests),

				// Email-change requests (ADR 0078).
				GetEmailChangeRequest:        query.NewGetEmailChangeRequestHandler(emailChangeRequests),
				ListMyEmailChangeRequests:    query.NewListMyEmailChangeRequestsHandler(emailChangeRequests),
				ListStaffEmailChangeRequests: query.NewListStaffEmailChangeRequestsHandler(emailChangeRequests),
			},
		},
	}, nil
}

// ----- Platform wiring (ADR 0059 — Slice 1) -------------------------------

// platformWiringResult is the output of buildPlatformApp — used by run
// to attach the Platform routes. cmd/worker wires the platform-side
// outbox forwarder + subscriber router via its own buildPlatformWorker.
type platformWiringResult struct {
	App platformapp.Application
}

// buildPlatformApp wires the Platform module per ADR 0059. Reuses the
// same pgxpool + transactor as Identity (single DB, schema-per-module
// per ADR 0001). Returns an Application + the concrete repository
// pointers — main()'s newServer threads the Application into the HTTP
// handler tree.
func buildPlatformApp(pool *pgxpool.Pool, now func() time.Time) platformWiringResult {
	tx := pg.NewTransactor(pool)

	contacts := platformadapters.NewUnverifiedContactRepository(pool, tx)
	calls := platformadapters.NewVerificationCallRepository(pool, tx)
	leads := platformadapters.NewPlatformLeadRepository(pool, tx)
	credits := platformadapters.NewLeadCreditRepository(pool, tx)
	tiers := platformadapters.NewLeadTierReader(pool)
	contactReader := platformadapters.NewUnverifiedContactReader(pool, tx)
	outboxEnq := platformadapters.NewOutboxEnqueuer()

	// Platform aggregate-ID factories (Pure Domain refactor — see
	// buildIdentityApp for the canon).
	newContactID := func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }
	newCallID := func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }
	newLeadID := func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }
	newPurchaseID := func() string { return ids.NewV7().String() }

	return platformWiringResult{
		App: platformapp.Application{
			Commands: platformapp.Commands{
				CreateUnverifiedContact: platformcommand.NewCreateUnverifiedContactHandler(contacts, now, newContactID),
				LogVerificationCall:     platformcommand.NewLogVerificationCallHandler(tx, calls, contacts, now, newCallID),
				VerifyUnverifiedContact: platformcommand.NewVerifyUnverifiedContactHandler(tx, contacts, leads, outboxEnq, now, newLeadID),
				RejectUnverifiedContact: platformcommand.NewRejectUnverifiedContactHandler(contacts, now),
				PurchaseLead:            platformcommand.NewPurchaseLeadHandler(tx, leads, credits, tiers, outboxEnq, now, newPurchaseID),
				TopupLeadCredits:        platformcommand.NewTopupLeadCreditsHandler(tx, credits, now),
			},
			Queries: platformapp.Queries{
				ListUnverifiedContacts: platformquery.NewListUnverifiedContactsHandler(contactReader),
				BrowseMarketplace:      platformquery.NewBrowseMarketplaceHandler(leads),
				GetLeadCreditBalance:   platformquery.NewGetLeadCreditBalanceHandler(credits),
			},
		},
	}
}

// ----- Inventory wiring (ADR 0061 — Slice 1) -------------------------------

// buildInventoryApp wires the Inventory Application from a pgxpool.
// Mirror of buildIdentityApp at a smaller scale — single bounded context,
// no JWT issuance / cache concerns.
//
// All inventory adapters share the same pgxpool + Transactor as identity
// per CLAUDE.md "Each module owns its Postgres schema. No cross-schema
// joins" — same connection pool, distinct schemas, distinct outboxes.
//
// The catalogue import kinds (products, batches) land through the import ledger and spend the
// per-company bulk budget, built once in main (imports): a zero importDeps (a fixture that imports
// nothing) leaves them unwired.
func buildInventoryApp(pool *pgxpool.Pool, hybridCache *cache.HybridCache, imports importDeps) inventoryapp.Application {
	tx := pg.NewTransactor(pool)
	products := inventoryadapters.NewProductRepository(pool, tx)
	productReader := inventoryadapters.NewProductReader(pool, tx)
	batches := inventoryadapters.NewBatchRepository(pool, tx)
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	gstDefaults := refdata.NewGstDefaultReaderPG(pool, hybridCache)
	// The company expiry rule (business day, cut-off, the one SQL bound) is read
	// from the Inventory replica of the policy; it joins the caller transaction.
	policyReplica := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	window := inventorysellability.NewResolver(policyReplica, time.Now)

	// Inventory aggregate-ID factories (Pure Domain refactor).
	newProductID := func() product.ID { return product.ID(ids.NewV7().String()) }
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	newMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }

	inventory := inventoryapp.Application{
		Commands: inventoryapp.Commands{
			CreateProduct:     inventorycommand.NewCreateProductHandler(products, policyReplica, time.Now, newProductID),
			UpdateProduct:     inventorycommand.NewUpdateProductHandler(products, policyReplica, time.Now),
			DeactivateProduct: inventorycommand.NewDeactivateProductHandler(products, time.Now),
			ReactivateProduct: inventorycommand.NewReactivateProductHandler(products, time.Now),
			AddBatch:          inventorycommand.NewAddBatchHandler(tx, products, batches, movements, window, time.Now, newBatchID, newMovementID),
			LogStockMovement:  inventorycommand.NewLogStockMovementHandler(tx, batches, movements, window, time.Now, newMovementID),
			FillBatch:         inventorycommand.NewFillBatchHandler(batches, window, time.Now),
		},
		Queries: inventoryapp.Queries{
			GetProduct:               inventoryquery.NewGetProductHandler(productReader, window),
			ListProductsPage:         inventoryquery.NewListProductsPageHandler(productReader, window),
			CountProductsByStatus:    inventoryquery.NewCountProductsByStatusHandler(productReader),
			GetBatch:                 inventoryquery.NewGetBatchHandler(batches, window),
			ListBatchesByProduct:     inventoryquery.NewListBatchesByProductHandler(batches, window),
			ListBatchMovementsPage:   inventoryquery.NewListBatchMovementsPageHandler(movements),
			ListProductMovementsPage: inventoryquery.NewListProductMovementsPageHandler(inventoryadapters.NewProductMovementReader(pool, tx)),
			FefoBatches:              inventoryquery.NewFefoBatchesHandler(batches, window),
			ListProductCategories:    inventoryquery.NewListProductCategoriesHandler(inventoryadapters.NewProductCategoryReader(gstDefaults)),
			ScheduleUsage:            inventoryquery.NewScheduleUsageHandler(inventoryadapters.NewScheduleUsageReader(pool, tx)),
			GetPolicy:                inventoryquery.NewGetPolicyHandler(policyReplica),
		},
	}
	if imports.Ledger == nil {
		return inventory
	}
	// A batch's maker and a product's contract manufacturer resolve to Purchase's suppliers
	// through the chunk's transaction (ADR 0072).
	supplierFacts := bridges.SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(purchaseadapters.NewReader(pool, tx))}
	inventory.Commands.ImportProducts = inventorycommand.NewImportProductsHandler(tx, products, policyReplica, supplierFacts,
		imports.Ledger, inventoryadapters.NewOutboxEnqueuer(), imports.Budget, time.Now, newProductID, ids.NewV7)
	inventory.Commands.ImportBatches = inventorycommand.NewImportBatchesHandler(tx, batches, movements, policyReplica, supplierFacts,
		imports.Ledger, inventoryadapters.NewOutboxEnqueuer(), imports.Budget, time.Now, newBatchID, newMovementID, ids.NewV7)
	return inventory
}

// ----- CRM wiring ------------------------------------------------------------

// crmWiringResult is the output of buildCrmApp — used by run to attach
// the CRM routes. The worker side (subscriber + outbox forwarder) lives
// in cmd/worker/main.go.
type crmWiringResult struct {
	App crmapp.Application
}

// buildCrmApp wires the CRM module per ADR 0060. Reuses the same
// pgxpool + transactor as Identity / Platform — single DB,
// schema-per-module per ADR 0001.
func buildCrmApp(pool *pgxpool.Pool, now func() time.Time) crmWiringResult {
	tx := pg.NewTransactor(pool)

	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	calls := crmadapters.NewCallLogRepository(pool, tx)
	history := crmadapters.NewAssignmentHistoryRepository(pool, tx)
	reminders := crmadapters.NewReminderRepository(pool, tx)

	newCrmLeadID := func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }
	newCallLogID := func() calllog.ID { return calllog.ID(ids.NewV7().String()) }
	newHistoryID := func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }
	newReminderID := func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) }

	tree := newProductionHierarchyReader(tx)
	assignLead := crmcommand.NewAssignLeadHandler(leads, history, reminders, tx, tree, now, newHistoryID)
	return crmWiringResult{
		App: crmapp.Application{
			// the team tier of the lead scope walks the reporting tree (ADR 0075, 0076); the same
			// reader names who has left and who stands in for them
			LeadTeam:  tree,
			Directory: tree,
			Holdings:  crmadapters.NewHoldingsReader(pool, tx),
			Commands: crmapp.Commands{
				IngestPurchasedLead:   crmcommand.NewIngestPurchasedLeadHandler(leads, now, newCrmLeadID),
				CreateLead:            crmcommand.NewCreateLeadHandler(leads, leads, history, tx, tree, now, newCrmLeadID, newHistoryID),
				UpdateLeadProfile:     crmcommand.NewUpdateLeadProfileHandler(leads, leads, tx, now),
				AssignLead:            assignLead,
				BulkAssignLeads:       crmcommand.NewBulkAssignLeadsHandler(assignLead, leads, tx, func() string { return ids.NewV7().String() }),
				ChangeLeadStage:       crmcommand.NewChangeLeadStageHandler(leads, now),
				ChangeLeadTemperature: crmcommand.NewChangeLeadTemperatureHandler(leads, now),
				LogCall:               crmcommand.NewLogCallHandler(leads, calls, tx, now, newCallLogID),
				ConvertLead:           crmcommand.NewConvertLeadHandler(leads, now),
				LoseLead:              crmcommand.NewLoseLeadHandler(leads, now),
				CreateReminder:        crmcommand.NewCreateReminderHandler(leads, reminders, tx, now, newReminderID),
				MarkReminderSent:      crmcommand.NewMarkReminderSentHandler(reminders, leads, now),
				CancelReminder:        crmcommand.NewCancelReminderHandler(reminders, leads, now),
			},
			Queries: crmapp.Queries{
				GetLead:              crmquery.NewGetLeadHandler(leads),
				ListLeads:            crmquery.NewListLeadsHandler(leads),
				ListPendingReminders: crmquery.NewListPendingRemindersHandler(reminders),

				ListAssignmentHistory: crmquery.NewListAssignmentHistoryHandler(history),
				ListCallLogs:          crmquery.NewListCallLogsHandler(calls),

				ListReminderAssignments: crmquery.NewListReminderAssignmentsHandler(crmadapters.NewReminderAssignmentHistoryPG(pool, tx)),
				ListClosedLeadReminders: crmquery.NewListClosedLeadRemindersHandler(reminders),
			},
		},
	}
}

// ----- Tasks wiring ----------------------------------------------------------

// buildTasksApp wires the Tasks module per BRD §6.8 (Phase C.2). Shares
// the pool + transactor with Identity / Platform / CRM. MembershipReader
// binds to the identity-side composition-root adapter declared in
// tasks_hierarchy_bridge.go; the work-item scope reads the shared reporting-tree reader.
func buildTasksApp(pool *pgxpool.Pool, now func() time.Time) tasksapp.Application {
	tx := pg.NewTransactor(pool)

	repo := tasksadapters.NewWorkItemRepository(pool, tx)
	tree := newProductionHierarchyReader(tx)
	members := bridges.TaskMembers{Directory: tree}
	newWorkItemID := func() workitem.ID { return workitem.ID(ids.NewV7().String()) }
	reassign := taskscommand.NewReassignWorkItemHandler(repo, members, now)

	return tasksapp.Application{
		// the team tier of the work-item scope walks the reporting tree (ADR 0076 section 2.3)
		Team: tree,
		Commands: tasksapp.Commands{
			CreateWorkItem:        taskscommand.NewCreateWorkItemHandler(repo, members, now, newWorkItemID),
			StartWorkItem:         taskscommand.NewStartWorkItemHandler(repo, now),
			CompleteWorkItem:      taskscommand.NewCompleteWorkItemHandler(repo, now),
			CancelWorkItem:        taskscommand.NewCancelWorkItemHandler(repo, now),
			ReassignWorkItem:      reassign,
			BulkReassign:          taskscommand.NewBulkReassignWorkItemsHandler(reassign, repo, func() string { return ids.NewV7().String() }),
			MarkOverdue:           taskscommand.NewMarkOverdueHandler(repo, now),
			AutoCreateFromCallLog: taskscommand.NewAutoCreateFromCallLogHandler(repo, now, newWorkItemID),
			AutoCreateFollowUp:    taskscommand.NewAutoCreateFollowUpHandler(repo, now, newWorkItemID),
			AutoCompleteBySource:  taskscommand.NewAutoCompleteBySourceHandler(repo, now),
		},
		Queries: tasksapp.Queries{
			GetWorkItem:   tasksquery.NewGetWorkItemHandler(repo),
			ListWorkItems: tasksquery.NewListWorkItemsHandler(repo),
			Dashboard:     tasksquery.NewDashboardHandler(repo, now),

			HandoverSummary: tasksquery.NewHandoverSummaryHandler(repo),
			ListAssignments: tasksquery.NewListAssignmentsHandler(tasksadapters.NewAssignmentHistoryPG(pool, tx)),
		},
	}
}

// buildCompanySettingsApp wires the company_settings module (ADR 0070): the
// versioned commerce policy, its history and the GST rate list. The tenant
// registered seed subscriber and the daily republish job live in cmd/worker.
func buildCompanySettingsApp(pool *pgxpool.Pool, now func() time.Time) companysettingsapp.Application {
	tx := pg.NewTransactor(pool)
	repo := companysettingsadapters.NewSettingsRepository(pool, tx)
	history := companysettingsadapters.NewSettingsHistoryReader(pool, tx)
	newRateID := func() string { return ids.NewV7().String() }
	bankAccounts := companysettingsadapters.NewBankAccountRepository(pool, tx)
	// Inventory knows which drug schedule classes products carry; this module cannot read
	// its schema, so the composition root binds the port to an Inventory query.
	usage := scheduleUsageBridge{usage: inventoryquery.NewScheduleUsageHandler(inventoryadapters.NewScheduleUsageReader(pool, tx))}

	return companysettingsapp.Application{
		Commands: companysettingsapp.Commands{
			ChangeSettings: companysettingscommand.NewChangeSettingsHandler(repo, usage, now),
			AddGSTRate:     companysettingscommand.NewAddGSTRateHandler(repo, now, newRateID),
			UpdateGSTRate:  companysettingscommand.NewUpdateGSTRateHandler(repo, now),

			AddScheduleClass:        companysettingscommand.NewAddScheduleClassHandler(repo, now, newRateID),
			RenameScheduleClass:     companysettingscommand.NewRenameScheduleClassHandler(repo, now),
			DeactivateScheduleClass: companysettingscommand.NewDeactivateScheduleClassHandler(repo, now),
			ReactivateScheduleClass: companysettingscommand.NewReactivateScheduleClassHandler(repo, now),

			SeedSettings: companysettingscommand.NewSeedSettingsHandler(repo, now),
			Republish:    companysettingscommand.NewRepublishHandler(repo, now),

			CreateBankAccount:    companysettingscommand.NewCreateBankAccountHandler(bankAccounts, now, func() bankaccount.ID { return bankaccount.ID(ids.NewV7().String()) }),
			UpdateBankAccount:    companysettingscommand.NewUpdateBankAccountHandler(bankAccounts, now),
			SetBankAccountActive: companysettingscommand.NewSetBankAccountActiveHandler(bankAccounts, now),
		},
		Queries: companysettingsapp.Queries{
			GetSettings:  companysettingsquery.NewGetSettingsHandler(repo),
			ListHistory:  companysettingsquery.NewListHistoryHandler(history),
			ListGSTRates: companysettingsquery.NewListGSTRatesHandler(repo),

			ListScheduleClasses: companysettingsquery.NewListScheduleClassesHandler(repo),

			ListBankAccounts: companysettingsquery.NewListBankAccountsHandler(bankAccounts),
			GetBankAccount:   companysettingsquery.NewGetBankAccountHandler(bankAccounts),
		},
	}
}

// buildDispatchApp wires the Dispatch module per ADR 0063 (BRD §6.6).
// Shares the pool + transactor; the create command runs under a UoW while
// the status transitions use the repository's own UpdateByID tx.
func buildDispatchApp(pool *pgxpool.Pool, now func() time.Time) dispatchapp.Application {
	return buildDispatchAppWith(pool, now, dispatchWiringHooks{})
}

// dispatchWiringHooks is a seam for tests: each hook wraps one part of the dispatch
// transaction as the production constructor built it, so a proof can make a step fail after it
// did its work and still run the production wiring (never a hand-built copy of it). The zero
// value wraps nothing.
type dispatchWiringHooks struct {
	notes func(consignmentnote.Repository) consignmentnote.Repository
	order func(dispatchcommand.OrderShipper) dispatchcommand.OrderShipper
	stock func(dispatchcommand.StockShipper) dispatchcommand.StockShipper
	// shipBatches and shipLedger wrap the batch repository and the reservation ledger the
	// stock step is built from (a proof that must control the order locks are taken in).
	shipBatches func(batch.Repository) batch.Repository
	shipLedger  func(inventorycommand.ReservationLedger) inventorycommand.ReservationLedger
}

func buildDispatchAppWith(pool *pgxpool.Pool, now func() time.Time, hooks dispatchWiringHooks) dispatchapp.Application {
	tx := pg.NewTransactor(pool)
	repo := dispatchadapters.NewConsignmentNoteRepository(pool, tx)
	// The dispatch moves stock, order and note in ONE transaction (ADR 0072). Orders and
	// Inventory each supply one step, bound here because modules never import each other;
	// every repository the steps call joins the transaction the handler opens.
	orderShipper := bridges.OrderShipper{Dispatch: orderscommand.NewDispatchOrderHandler(ordersadapters.NewOrderRepository(pool, tx), now)}
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	var shipBatches batch.Repository = inventoryadapters.NewBatchRepository(pool, tx)
	if hooks.shipBatches != nil {
		shipBatches = hooks.shipBatches(shipBatches)
	}
	var shipLedger inventorycommand.ReservationLedger = movements
	if hooks.shipLedger != nil {
		shipLedger = hooks.shipLedger(shipLedger)
	}
	stockShipper := bridges.StockShipper{Ship: inventorycommand.NewShipOrderStockHandler(
		shipBatches, movements, shipLedger,
		inventorysellability.NewResolver(inventoryadapters.NewPolicyReplicaRepository(pool, tx), now),
		now, func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) })}
	newID := func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }
	// a note names its order (Orders' number) and the order's customer (CRM's name), batched per read (RW2-2)
	noteNames := dispatchquery.WithNames(ordersadapters.NewOrderNumbers(pool, tx), crmadapters.NewLeadDirectory(pool, tx))

	var notes consignmentnote.Repository = repo
	if hooks.notes != nil {
		notes = hooks.notes(notes)
	}
	var orderStep dispatchcommand.OrderShipper = orderShipper
	if hooks.order != nil {
		orderStep = hooks.order(orderStep)
	}
	var stockStep dispatchcommand.StockShipper = stockShipper
	if hooks.stock != nil {
		stockStep = hooks.stock(stockStep)
	}
	// goods leave only for a customer with an address and a pincode (CRM, inside the dispatch tx)
	customerAddress := bridges.CustomerAddress{Facts: crmquery.NewLeadAddressFactsHandler(crmadapters.NewLeadDirectory(pool, tx))}

	return dispatchapp.Application{
		// a consignment note follows its order's lead scope (ADR 0076 N-9)
		LeadTeam:        newProductionHierarchyReader(tx),
		LeadAssignments: newCrmLeadAssignments(pool, tx),
		OrderLeads:      orderLeadLookup{tx: tx},
		Commands: dispatchapp.Commands{
			CreateConsignmentNote: dispatchcommand.NewCreateConsignmentNoteHandler(tx, repo, now, newID),
			MarkDispatched:        dispatchcommand.NewMarkDispatchedHandler(tx, notes, orderStep, stockStep, customerAddress, now),
			MarkInTransit:         dispatchcommand.NewMarkInTransitHandler(repo, now),
			MarkDelivered:         dispatchcommand.NewMarkDeliveredHandler(repo, now),
			MarkFailed:            dispatchcommand.NewMarkFailedHandler(repo, now),
		},
		Queries: dispatchapp.Queries{
			GetConsignmentNote:        dispatchquery.NewGetConsignmentNoteHandler(repo, noteNames),
			GetConsignmentNoteByOrder: dispatchquery.NewGetConsignmentNoteByOrderHandler(repo, noteNames),
			ListConsignmentNotes: dispatchquery.NewListConsignmentNotesPageHandler(
				dispatchadapters.NewConsignmentNoteReader(pool, tx), newCrmLeadAssignments(pool, tx), noteNames),
		},
	}
}

// buildOrdersApp wires the Orders module per ADR 0063 (BRD §6.4): the
// quote→order lifecycle, gapless FY invoice numbering, payments + credit
// notes. Saga subscribers (auto-invoice, consignment-created/delivered) live
// in cmd/worker.
// buildOrdersApprovalReads is Orders' discount and write-off request reads: the Orders routes and
// the Home's approvals window share them, so the queue the Home counts is the queue the box lists.
func buildOrdersApprovalReads(pool *pgxpool.Pool, tx *pg.Transactor) ordersquery.ApprovalReads {
	deciders := ordersdecide.New(newProductionHierarchyReader(tx), ordersadapters.NewPolicyReplicaRepository(pool, tx))
	return ordersquery.NewApprovalReads(ordersadapters.NewApprovalRepository(pool, tx), deciders,
		bridges.MemberNames{Identity: adapters.NewHomeFacts(pool, tx)},
		ordersquery.WithCustomers(crmadapters.NewLeadDirectory(pool, tx)))
}

// buildOrdersApp wires Orders; imports carries the per-row import kinds' shared pieces (the ledger, the
// budget), built once in main: a zero importDeps (a fixture that imports nothing) leaves the
// customer_accounts import unwired.
func buildOrdersApp(pool *pgxpool.Pool, now func() time.Time, imports importDeps) ordersapp.Application {
	tx := pg.NewTransactor(pool)
	quotations := ordersadapters.NewQuotationRepository(pool, tx)
	orders := ordersadapters.NewOrderRepository(pool, tx)
	invoices := ordersadapters.NewInvoiceRepository(pool, tx)
	creditNotes := ordersadapters.NewCreditNoteRepository(pool, tx)
	payments := ordersadapters.NewPaymentRepository(pool, tx)
	openingReceivables := ordersadapters.NewOpeningReceivableRepository(pool, tx)
	allocator := ordersadapters.NewInvoiceNumberAllocator(pool)
	documentNumbers := ordersadapters.NewDocumentNumberAllocator(pool)
	// the customer's name and phone on every order and quotation, and the customer-name search, come
	// from CRM's lead directory (Orders keeps only the lead id)
	customers := ordersquery.WithCustomers(crmadapters.NewLeadDirectory(pool, tx))
	businessDay := ordersquery.WithPolicy(ordersadapters.NewPolicyReplicaRepository(pool, tx)) // placed_from / placed_to in the company's day
	enqueuer := ordersadapters.NewOutboxEnqueuer()
	// Inventory knows which batches an order holds and when they expire; this module
	// cannot read its schema, so the composition root binds the pack gate to an
	// Inventory query judged on the company business day.
	heldStock := inventoryadapters.NewStockMovementRepository(pool, tx)
	stockGuard := bridges.HeldStockExpiry{Held: inventoryquery.NewOrderHoldExpiryHandler(
		heldStock, inventorysellability.NewResolver(inventoryadapters.NewPolicyReplicaRepository(pool, tx), now))}
	newQuotationID := func() quotation.ID { return quotation.ID(ids.NewV7().String()) }
	newOrderID := func() order.ID { return order.ID(ids.NewV7().String()) }
	newInvoiceID := func() invoice.ID { return invoice.ID(ids.NewV7().String()) }
	newCreditNoteID := func() creditnote.ID { return creditnote.ID(ids.NewV7().String()) }
	newPaymentID := func() payment.ID { return payment.ID(ids.NewV7().String()) }
	newRowID := func() string { return ids.NewV7().String() }
	receivables := ordersadapters.NewReceivableStore(pool, tx)
	cheques := ordersadapters.NewChequeRepository(pool, tx)
	newChequeID := func() cheque.ID { return cheque.ID(ids.NewV7().String()) }
	policyReplica := ordersadapters.NewPolicyReplicaRepository(pool, tx)
	customerAccounts := ordersadapters.NewCustomerAccountRepository(pool, tx)
	depositSlips := ordersadapters.NewDepositSlipRepository(pool, tx)
	standardTerms := orderscommand.NewStandardTerms(customerAccounts, policyReplica)
	// Company settings own the bank accounts a slip is paid into; Orders cannot read that schema, so the
	// composition root binds the port to the company settings query.
	bankAccountQuery := companysettingsquery.NewGetBankAccountHandler(companysettingsadapters.NewBankAccountRepository(pool, tx))
	clearCheque := orderscommand.NewClearChequeHandler(tx, cheques, payments, orders, policyReplica, now, newPaymentID)

	// Which orders a caller sees follows the lead's assignee and the reporting hierarchy
	// (leadscope, ADR 0075); both live in other modules, so the composition root answers them.
	leadAssignments := newCrmLeadAssignments(pool, tx)
	team := newProductionHierarchyReader(tx)

	// Price integrity: every price on a quotation line comes from Inventory's product master.
	prices := bridges.CatalogPrices{Prices: inventoryquery.NewProductPricesHandler(inventoryadapters.NewProductReader(pool, tx),
		inventorysellability.NewResolver(inventoryadapters.NewPolicyReplicaRepository(pool, tx), now))}
	approvals := ordersadapters.NewApprovalRepository(pool, tx)
	writeOffs := ordersadapters.NewWriteOffRepository(pool, tx)
	balances := ordersadapters.NewReceivableBalances(pool, tx)
	deciders := ordersdecide.New(team, policyReplica)
	approvalReads := buildOrdersApprovalReads(pool, tx)
	newApprovalID := func() approval.ID { return approval.ID(ids.NewV7().String()) }
	newWriteOffID := func() writeoff.ID { return writeoff.ID(ids.NewV7().String()) }

	// Sales targets: the tree's people are Identity's and the product names Inventory's, so the
	// composition root binds them; the business day (which month is past) is the company's policy.
	targetReader := ordersadapters.NewTargetReader(pool, tx)
	people, products := newTargetPeople(pool, tx), targetProducts{tx: tx}
	businessOffset := func(ctx context.Context, tenantID tenant.ID) (int, error) {
		v, err := policyReplica.ReadPolicy(ctx, tenantID)
		if err != nil {
			return 0, fmt.Errorf("read policy: %w", err)
		}
		return v.Policy.Expiry.BusinessDayUTCOffsetMinutes, nil
	}

	// a quotation is taxed between the company's state (Identity: its GSTIN) and the customer lead's
	// (CRM: the state on the lead), read when each revision is made (PUR-I26)
	supplyStates := bridges.SupplyStates{Tenants: adapters.NewTenantRepository(pool, tx), Tx: tx}
	// an invoice is issued only on held batches with an MRP, by a company with its GSTIN and state, to a
	// customer with a state, as each is recorded when it is issued (an imported record may lack one)
	invoiceGuards := orderscommand.InvoiceOrderDeps{
		Stock: stockGuard, MRP: bridges.HeldStockMRP{Held: inventoryquery.NewOrderHoldMRPHandler(heldStock)},
		Parties: supplyStates, Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx),
	}
	// an order confirmed past a credit hold names its overrider (Identity's member directory, RCV-M27)
	overriders := ordersquery.WithMemberNames(bridges.MemberNames{Identity: adapters.NewHomeFacts(pool, tx)})

	ordersApp := ordersapp.Application{
		LeadTeam: team,
		Leads:    leadAssignments,
		Commands: ordersapp.Commands{
			CreateQuotation:         orderscommand.NewCreateQuotationHandler(tx, quotations, documentNumbers, prices, policyReplica, supplyStates, standardTerms, now, newQuotationID),
			ReviseQuotation:         orderscommand.NewReviseQuotationHandler(tx, quotations, approvals, prices, policyReplica, supplyStates, standardTerms, now),
			ApproveQuotation:        orderscommand.NewApproveQuotationHandler(tx, quotations, orders, approvals, documentNumbers, policyReplica, leadAssignments, now, newOrderID),
			RejectQuotation:         orderscommand.NewRejectQuotationHandler(tx, quotations, approvals, now),
			RequestDiscountApproval: orderscommand.NewRequestDiscountApprovalHandler(tx, quotations, approvals, policyReplica, now, newApprovalID),
			PostWriteOff: orderscommand.NewPostWriteOffHandler(tx, orders, writeOffs, approvals, balances, documentNumbers, policyReplica, now,
				newWriteOffID, newApprovalID),
			DecideApproval:     orderscommand.NewDecideApprovalHandler(tx, approvals, deciders, orders, writeOffs, balances, documentNumbers, now, newWriteOffID),
			RecordTokenPayment: orderscommand.NewRecordTokenPaymentHandler(tx, orders, payments, now, newPaymentID),
			ConfirmOrder:       orderscommand.NewConfirmOrderHandler(tx, orders, quotations, payments, enqueuer, customerAccounts, customerAccounts, policyReplica, now),
			PackOrder:          orderscommand.NewPackOrderHandler(tx, orders, enqueuer, stockGuard, now),
			InvoiceOrder:       orderscommand.NewInvoiceOrderHandler(tx, orders, invoices, allocator, invoiceGuards, now, newInvoiceID),
			AttachConsignment:  orderscommand.NewAttachConsignmentHandler(orders),
			MarkOrderDelivered: orderscommand.NewMarkOrderDeliveredHandler(orders, now),
			CompleteOrder:      orderscommand.NewCompleteOrderHandler(orders, now),
			CancelOrder:        orderscommand.NewCancelOrderHandler(orders, now),
			RecordPayment:      orderscommand.NewRecordPaymentHandler(orders, openingReceivables, payments, now, newPaymentID),
			MintCreditNote:     orderscommand.NewMintCreditNoteHandler(tx, creditNotes, invoices, orders, allocator, now, newCreditNoteID),
			SetTargets:         orderscommand.NewSetTargetsHandler(tx, ordersadapters.NewTargetPlanRepository(pool, tx), people, products, businessOffset, now),
			ChangeDueDate:      orderscommand.NewChangeDueDateHandler(tx, receivables, policyReplica, now, newRowID),
			LogReminder:        orderscommand.NewLogReminderHandler(tx, receivables, now, newRowID),
			SetCustomerAccount: orderscommand.NewSetCustomerAccountHandler(tx, customerAccounts, now),

			RecordCheque:         orderscommand.NewRecordChequeHandler(cheques, orders, policyReplica, now, newChequeID),
			RecordChequeSeries:   orderscommand.NewRecordChequeSeriesHandler(tx, cheques, orders, policyReplica, now, newChequeID),
			SetChequeAllocations: orderscommand.NewSetChequeAllocationsHandler(tx, cheques, payments, orders, policyReplica, now, newPaymentID),
			DepositCheque:        orderscommand.NewDepositChequeHandler(tx, cheques, depositSlips, policyReplica, now),
			ClearCheque:          clearCheque,
			BounceCheque:         orderscommand.NewBounceChequeHandler(tx, cheques, payments, orders, policyReplica, now, newPaymentID),
			RepresentCheque:      orderscommand.NewRepresentChequeHandler(cheques, policyReplica, now),
			ReturnCheque:         orderscommand.NewReturnChequeHandler(tx, cheques, depositSlips, policyReplica, now),
			ChequeNotice:         orderscommand.NewChequeNoticeHandler(cheques, policyReplica, now),
			FileChequeComplaint:  orderscommand.NewFileChequeComplaintHandler(cheques, policyReplica, now),
			SettleCheque:         orderscommand.NewSettleChequeHandler(cheques, policyReplica, now),

			CreateDepositSlip:     orderscommand.NewCreateDepositSlipHandler(tx, depositSlips, cheques, bankAccountBridge{get: bankAccountQuery}, documentNumbers, now, func() depositslip.ID { return depositslip.ID(ids.NewV7().String()) }),
			SetDepositSlipCheques: orderscommand.NewSetDepositSlipChequesHandler(tx, depositSlips, cheques, now),
			DepositSlip:           orderscommand.NewDepositSlipHandler(tx, depositSlips, cheques, policyReplica, now),
			ClearDepositSlip:      orderscommand.NewClearDepositSlipHandler(tx, depositSlips, clearCheque),
		},
		Queries: ordersapp.Queries{
			GetOrder:                 ordersquery.NewGetOrderHandler(orders, leadAssignments, customers, overriders),
			ListOrdersPage:           ordersquery.NewListOrdersPageHandler(ordersadapters.NewOrderReader(pool, tx), leadAssignments, customers, businessDay, overriders, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			ListQuotationsPage:       ordersquery.NewListQuotationsPageHandler(ordersadapters.NewQuotationReader(pool, tx), leadAssignments, customers, businessDay, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetQuotation:             ordersquery.NewGetQuotationHandler(quotations, leadAssignments, customers),
			GetInvoiceByOrder:        ordersquery.NewGetInvoiceByOrderHandler(orders, invoices, leadAssignments),
			ListPaymentsByOrder:      ordersquery.NewListPaymentsByOrderHandler(orders, payments, leadAssignments),
			ListCreditNotesByOrder:   ordersquery.NewListCreditNotesByOrderHandler(orders, invoices, creditNotes, leadAssignments),
			GetPolicy:                ordersquery.NewGetPolicyHandler(ordersadapters.NewPolicyReplicaRepository(pool, tx)),
			ListApprovals:            ordersquery.NewListApprovalsHandler(approvalReads),
			GetApproval:              ordersquery.NewGetApprovalHandler(approvalReads),
			OldestDecidableApprovals: ordersquery.NewOldestDecidableApprovalsHandler(approvalReads),
			QuotationDiscount:        ordersquery.NewQuotationDiscountHandler(approvalReads),
			PricingRules:             ordersquery.NewPricingRulesHandler(approvalReads),
			OrderReceivable:          ordersquery.NewOrderReceivableHandler(balances),
			ListWriteOffsByOrder:     ordersquery.NewListWriteOffsByOrderHandler(orders, writeOffs, leadAssignments),
			GetTargets:               ordersquery.NewGetTargetsHandler(targetReader, people, products, policyReplica, now),
			GetTargetHistory:         ordersquery.NewGetTargetHistoryHandler(targetReader, people, products),
			ListReceivables:          ordersquery.NewListReceivablesPageHandler(receivables, leadAssignments, customers, businessDay, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetReceivable:            ordersquery.NewGetReceivableHandler(receivables, leadAssignments, customers, businessDay),
			GetOpeningReceivable:     ordersquery.NewGetOpeningReceivableHandler(openingReceivables, receivables, payments, leadAssignments, customers, businessDay),
			ListCheques:              ordersquery.NewListChequesPageHandler(cheques, leadAssignments, customers, businessDay, ordersquery.WithListMeasure(otel.Meter("leadkart.orders"), slog.Default())),
			GetCheque:                ordersquery.NewGetChequeHandler(cheques, cheques, leadAssignments, customers, businessDay),
			ListDepositSlips:         ordersquery.NewListDepositSlipsPageHandler(depositSlips),
			GetDepositSlip:           ordersquery.NewGetDepositSlipHandler(depositSlips, depositSlips),
			GetCustomerAccount:       ordersquery.NewGetCustomerAccountHandler(customerAccounts, customerAccounts, leadAssignments, customers, businessDay),
			ListCustomerAccounts:     ordersquery.NewListCustomerAccountsHandler(customerAccounts, leadAssignments, customers, businessDay),
		},
	}
	return withOrdersImports(ordersApp, pool, imports, now)
}

// buildNotificationsApp wires the Notifications module per BRD §6.9. The HTTP
// inbox (this app) is the read + self-service-action side; the cross-module
// fan-out subscribers live in cmd/worker.
func buildNotificationsApp(pool *pgxpool.Pool, now func() time.Time) notificationsapp.Application {
	tx := pg.NewTransactor(pool)
	repo := notificationsadapters.NewNotificationRepository(pool, tx)
	newID := func() notification.ID { return notification.ID(ids.NewV7().String()) }

	return notificationsapp.Application{
		Commands: notificationsapp.Commands{
			CreateNotification: notificationscommand.NewCreateNotificationHandler(repo, now, newID),
			MarkRead:           notificationscommand.NewMarkNotificationReadHandler(repo, now),
			Dismiss:            notificationscommand.NewDismissNotificationHandler(repo, now),
			MarkAllRead:        notificationscommand.NewMarkAllReadHandler(repo, now),
		},
		Queries: notificationsapp.Queries{
			ListInbox:   notificationsquery.NewListInboxHandler(repo),
			UnreadCount: notificationsquery.NewUnreadCountHandler(repo),
		},
	}
}

// scheduleUsageBridge binds the company settings port (which drug schedule classes
// do products carry) to the Inventory query.
type scheduleUsageBridge struct {
	usage inventoryquery.ScheduleUsageHandler
}

func (b scheduleUsageBridge) ProductsWithSchedule(ctx context.Context, tenantID tenant.ID) (int64, error) {
	return b.usage.ProductsWithAnyClass(ctx, tenantID)
}
