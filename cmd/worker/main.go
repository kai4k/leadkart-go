// Package main is the LeadKart worker binary entrypoint.
//
// The worker owns the EVENT-PROCESSING side of the modular monolith:
// it polls every module's outbox table, publishes the rows onto a
// pub/sub layer (in-process Watermill GoChannel for v0.2; Redis Streams
// or Kafka for v0.3+), and runs the per-module subscriber router.
// `cmd/api` writes integration events to the outbox; `cmd/worker`
// drains them.
//
// Why a separate binary: per messaging.md doctrine + ADR 0008,
// subscriber lifecycles are independent of the request path. Co-
// hosting them with the public API meant a busy API host shared CPU
// with subscriber retries + exponential backoffs; one slow handler
// pinned a request thread that should have been answering customer
// traffic. Splitting also lets the worker scale horizontally on its
// own (N replicas of cmd/worker against the same Postgres outbox)
// without provisioning extra API capacity.
//
// Required environment (subset of internal/common/config/AppConfig):
//
//	LEADKART_POSTGRES__DSN              postgres DSN (leadkart_app role)
//	LEADKART_REDIS__ADDR                redis "host:port" (HybridCache L2)
//	LEADKART_LISTEN__WORKER_ADMIN       worker admin/probes listener (default ":9091")
//	LEADKART_CONFIG_FILE                optional YAML overlay before env
//
// JWT + Refresh config keys are unused by the worker (it doesn't issue
// tokens) but the validator still requires them — for v0.2 ops set
// the same values cmd/api uses; v0.3 splits the config struct.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/ThreeDotsLabs/watermill/components/forwarder"
	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"golang.org/x/sync/errgroup"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/obs"
	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// Tunings — same shape as cmd/api/main.go so the two binaries' admin
// behaviour stays consistent. Per-binary doc strings explain why.
const (
	// healthCheckTimeout — per-checker budget on /ready probes.
	healthCheckTimeout = 2 * time.Second
	// otelShutdownTimeout — OpenTelemetry exporter flush + close.
	otelShutdownTimeout = 10 * time.Second
	// redisPingTimeout caps the boot-time Redis reachability check.
	redisPingTimeout = 5 * time.Second
	// hybridCacheL1MaxItems sizes ristretto's MaxCost (entry budget).
	hybridCacheL1MaxItems = 10_000
	// shutdownTimeout caps how long the worker waits for in-flight
	// subscriber handlers to drain on SIGTERM.
	shutdownTimeout = 30 * time.Second
	// routerCloseTimeout is the messaging.Router's per-shutdown
	// CloseTimeout — must be ≤ shutdownTimeout.
	routerCloseTimeout = 25 * time.Second
	// healthcheckTimeout caps the distroless self-probe HTTP call.
	healthcheckTimeout = 3 * time.Second
)

func main() {
	// Distroless container HEALTHCHECK self-probe — same pattern as
	// cmd/api/main.go. The binary itself becomes the probe per
	// chainguard's "single-binary healthcheck" canon. Hits the worker
	// admin listener's /alive endpoint.
	if len(os.Args) >= 2 && os.Args[1] == replayCommand {
		if err := runReplay(context.Background(), os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "leadkart-worker %s: %v\n", replayCommand, err)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) >= 2 && (os.Args[1] == "-healthcheck" || os.Args[1] == "--healthcheck") {
		if err := healthcheck(); err != nil {
			fmt.Fprintf(os.Stderr, "leadkart-worker healthcheck: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := run(context.Background(), os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "leadkart-worker: %v\n", err)
		os.Exit(1)
	}
}

// healthcheck probes the worker admin listener's /alive endpoint.
// Reads LEADKART_LISTEN__WORKER_ADMIN to discover where the listener
// is bound — same env var the runtime config loader consumes, so probe
// + listener can never disagree.
func healthcheck() error {
	addr := os.Getenv("LEADKART_LISTEN__WORKER_ADMIN")
	if addr == "" {
		addr = ":9091"
	}
	if !strings.HasPrefix(addr, ":") {
		addr = ":" + addr
	}
	url := "http://127.0.0.1" + addr + "/alive"

	ctx, cancel := context.WithTimeout(context.Background(), healthcheckTimeout)
	defer cancel()

	// Loopback-only host (literal "127.0.0.1"); only the port is env-
	// derived. SSRF impossible for the same reasons documented on
	// cmd/api/main.go's healthcheck — see that file for the full
	// gosec annotation rationale.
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

// run is the testable entrypoint per Mat Ryer 2024.
//
//nolint:cyclop // composition root — wiring depth scales with subscriber + worker count by design; refactoring into helpers obscures the single-place dependency graph the manual-wiring canon protects.
func run(ctx context.Context, stdout *os.File) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.LoadWorker()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	// OTel install BEFORE the slog logger — see cmd/api/main.go for
	// the rationale (otelslog binds the LoggerProvider at handler
	// construction, not at Handle time).
	otelShutdown, err := obs.Setup(ctx, cfg.OTel)
	if err != nil {
		return fmt.Errorf("obs: %w", err)
	}

	// Worker uses a distinct service name so OTel backends can split
	// API vs. worker telemetry. cfg.OTel.ServiceName is "leadkart-api"
	// by default; override locally for the worker process.
	const workerServiceName = "leadkart-worker"
	logger := slog.New(obs.NewSlogHandler(
		slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: slog.LevelInfo}),
		workerServiceName,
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
		IncludeQueryParameters: false, // PII guard — see cmd/api/main.go.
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
	// ADR 0091: production does not start on a bucket that would not keep the documents.
	if _, err := wireObjectStore(ctx, cfg); err != nil {
		return err
	}

	// See cmd/api/main.go for the MaintNotificationsConfig rationale —
	// opt-out of the Redis Enterprise / ElastiCache CLIENT MAINT_NOTIFICATIONS
	// protocol we do not deploy against (go-redis 9.19's "auto" default
	// otherwise spawns a CircuitBreakerManager cleanup goroutine).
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

	pubsub := messaging.NewPubSub(watermill.NewSlogLogger(logger))
	defer func() { _ = pubsub.Close() }()

	// Single Watermill Forwarder drains the shared common.outbox relay and
	// republishes each event to its destination module topic (embedded in
	// the envelope by messaging.PublishOutbox). Replaces the four hand-rolled
	// per-module poll loops — per ADR 0064 the outbox is one shared relay.
	outboxForwarder, err := messaging.NewOutboxForwarder(pool, pubsub, watermill.NewSlogLogger(logger))
	if err != nil {
		return fmt.Errorf("outbox forwarder: %w", err)
	}

	// River background-job pool. No job deletes business data or the audit trail
	// (ADR 0071: we never delete any data). River's own
	// migrations run from cmd/migrate as the owner role (this process runs as
	// the application role and has no CREATE on public); fail fast if they have
	// not been applied.
	if err := jobs.RequireSchema(ctx, pool); err != nil {
		return err
	}
	workers := river.NewWorkers()

	// Every module is wired in its own wire_<module>.go over the same host dependencies; each hands back
	// its typed handlers and its periodic jobs, and registers its river workers on the one set.
	modules, inventoryRescanEnqueuer, err := wireModules(newHostDeps(pool, hybridCache, logger, time.Now), workers, cfg.JWT.SigningKey)
	if err != nil {
		return err
	}
	var cqrsHandlers []cqrs.EventHandler
	stalls := map[string]messaging.StallCounter{}
	periodics := []*river.PeriodicJob{jobs.DeadLetterReplayPeriodicJob()}
	for _, m := range modules {
		cqrsHandlers = append(cqrsHandlers, m.handlers...)
		periodics = append(periodics, m.periodics...)
		maps.Copy(stalls, m.stalls)
	}
	// The handlers marked replay-safe: the dead-letter counter and gauge tell their dead letters from the
	// ones that wait for a person, and the replay job delivers only theirs.
	replaySafe := messaging.ReplaySafeHandlerNames(cqrsHandlers)
	if err := messaging.RegisterDeadLetterGauges(ctx, pool, replaySafe, time.Now, logger); err != nil {
		return err
	}
	// One gauge for every saga, each counted by the module that owns it (a second registration would report twice).
	if err := messaging.RegisterSagaStallGauge(stalls, time.Now, logger); err != nil {
		return err
	}
	router, err := messaging.NewRouter(messaging.Deps{
		Subscriber:       pubsub,
		Publisher:        pubsub,
		Logger:           logger,
		IdempotencyInbox: messaging.NewIdempotentReceiver(pool),
		AuditWriter:      audit.NewWriter(pool, logger, time.Now),
		DeadLetters:      messaging.NewDeadLetterWriter(pool, logger, time.Now, replaySafe),
		CloseTimeout:     routerCloseTimeout,
		Retry:            messaging.DefaultRetry,
	})
	if err != nil {
		return fmt.Errorf("messaging router: %w", err)
	}
	// cqrs EventProcessor (ADR 0067): typed dispatch over the shared
	// router. The processor derives each handler's subscribe topic from
	// the event alias (identity.* → identity.events, platform.* →
	// platform.events) and decodes the payload via the WireAliasMarshaler;
	// router.AddCqrsHandler attaches the canonical resilience stack
	// (PoisonQueue + Idempotency + Audit + Retry + Recoverer) per handler.
	eventProcessor, err := messaging.NewEventProcessor(router.RawRouter(), pubsub, watermill.NewSlogLogger(logger))
	if err != nil {
		return fmt.Errorf("messaging event processor: %w", err)
	}
	if err := registerHandlers(router, eventProcessor, cqrsHandlers); err != nil {
		return err
	}
	// A handler attempt that timed out is dead-lettered after one retry; this delivers it
	// again, off the lane (bounded, with backoff; review G2b H1).
	if err := river.AddWorkerSafely(workers, jobs.NewDeadLetterReplayWorker(messaging.NewDeadLetterReplayer(pool, logger, replaySafe), logger, time.Now)); err != nil {
		return fmt.Errorf("register dead letter replay worker: %w", err)
	}
	riverClient, err := jobs.NewClient(jobs.Config{
		Pool:         pool,
		Workers:      workers,
		PeriodicJobs: periodics,
		Logger:       logger,
	})
	if err != nil {
		return fmt.Errorf("river client: %w", err)
	}

	health := obs.NewHealth([]obs.HealthChecker{
		obs.HealthCheckerFunc{N: "postgres", Fn: pool.Ping},
		obs.HealthCheckerFunc{N: "redis", Fn: func(ctx context.Context) error {
			return redisCli.Ping(ctx).Err()
		}},
	}, healthCheckTimeout)
	adminSrv := obs.NewAdminServer(cfg.Listen.WorkerAdmin, health)

	inventoryRescanEnqueuer.Bind(riverClient)
	return runWorkerServices(ctx, logger, outboxForwarder, router, riverClient, adminSrv)
}

// runWorkerServices runs the worker's long-lived services (outbox forwarder,
// subscriber router, river client, admin listener) under one errgroup until
// ctx cancels, then drives graceful shutdown. Split out of run so the
// composition root stays under the cyclomatic-complexity gate.
func runWorkerServices(
	ctx context.Context,
	logger *slog.Logger,
	outboxForwarder *forwarder.Forwarder,
	router *messaging.Router,
	riverClient *jobs.Client,
	adminSrv *http.Server,
) error {
	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		// Start draining only once the router is subscribed: a message published to
		// a topic with no subscriber is dropped by the in-process bus after the
		// forwarder has already deleted its outbox row.
		select {
		case <-router.Running():
		case <-gctx.Done():
			return nil
		}
		logger.Info("outbox forwarder starting")
		if err := outboxForwarder.Run(gctx); err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("outbox forwarder: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		logger.Info("subscriber router starting")
		if err := router.Run(gctx); err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("router: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		logger.Info("river client starting")
		if err := riverClient.Start(gctx); err != nil {
			return fmt.Errorf("river start: %w", err)
		}
		// Block until ctx cancels; Start spawns its own background
		// goroutines so we just need to wait for the shutdown signal
		// + then drive Stop on the returned client below.
		<-gctx.Done()
		stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := riverClient.Stop(stopCtx); err != nil {
			return fmt.Errorf("river stop: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		logger.Info("worker admin listening", "addr", adminSrv.Addr)
		if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("admin: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		<-gctx.Done()
		logger.Info("worker shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		_ = adminSrv.Shutdown(shutdownCtx)
		_ = outboxForwarder.Close()
		return router.Close()
	})

	if err := g.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// registerHandlers puts every module's typed handlers on the router, each with the canonical resilience stack. The
// worker and the wiring test both call it, so the test sees what the running router would hold.
func registerHandlers(router *messaging.Router, processor *cqrs.EventProcessor, handlers []cqrs.EventHandler) error {
	for _, h := range handlers {
		if err := router.AddCqrsHandler(processor, h); err != nil {
			return fmt.Errorf("register cqrs handler: %w", err)
		}
	}
	return nil
}
