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
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/forwarder"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"go.opentelemetry.io/otel"
	"golang.org/x/sync/errgroup"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy/hierarchypg"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/obs"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	companysettingsjobs "github.com/leadkart/leadkart-go/internal/companysettings/app/jobs"
	companysettingssubscribers "github.com/leadkart/leadkart-go/internal/companysettings/ports/subscribers"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmjobs "github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityjobs "github.com/leadkart/leadkart-go/internal/identity/app/jobs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importssubscribers "github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryjobs "github.com/leadkart/leadkart-go/internal/inventory/app/jobs"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	inventorysellability "github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformsubscribers "github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasejobs "github.com/leadkart/leadkart-go/internal/purchase/app/jobs"
	purchasesubscribers "github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	tasksjobs "github.com/leadkart/leadkart-go/internal/tasks/app/jobs"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	taskssubscribers "github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"

	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"

	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	dispatchsubscribers "github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersjobs "github.com/leadkart/leadkart-go/internal/orders/app/jobs"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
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
	if err := pg.VerifyApplicationPrivileges(ctx, pool, pg.PrivilegeCheck{Production: cfg.Env == "production", Logger: logger}); err != nil {
		return err
	}
	logger.InfoContext(ctx, "postgres connected")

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

	subWiring := buildSubscriberWiring(pool, hybridCache)

	pubsub := messaging.NewPubSub(watermill.NewSlogLogger(logger))
	defer func() { _ = pubsub.Close() }()

	tx := pg.NewTransactor(pool)
	// Single Watermill Forwarder drains the shared common.outbox relay and
	// republishes each event to its destination module topic (embedded in
	// the envelope by messaging.PublishOutbox). Replaces the four hand-rolled
	// per-module poll loops — per ADR 0064 the outbox is one shared relay.
	outboxForwarder, err := messaging.NewOutboxForwarder(pool, pubsub, watermill.NewSlogLogger(logger))
	if err != nil {
		return fmt.Errorf("outbox forwarder: %w", err)
	}

	crmLeads := crmadapters.NewCrmLeadRepository(pool, tx)
	crmReminders := crmadapters.NewReminderRepository(pool, tx)
	crmMatureScanner := crmadapters.NewMatureLeadScannerPG(pool, tx)
	newCrmLeadID := func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }
	newCrmReminderID := func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) }
	crmCreateReminder := crmcommand.NewCreateReminderHandler(crmLeads, crmReminders, tx, time.Now, newCrmReminderID)
	crmIngest := crmsubscribers.NewPurchasedLeadIngestor(
		crmcommand.NewIngestPurchasedLeadHandler(crmLeads, time.Now, newCrmLeadID), logger)
	crmCallback := crmsubscribers.NewCallbackReminderCreator(crmCreateReminder, logger)
	// ADR 0076 L4: a leaver's reminders are owned by their effective manager, on the row. The scan writes
	// it at creation, the membership events refresh it the moment a member leaves or returns, and the
	// hourly custody sweep repairs the rest. All three read the shared tree reader.
	reminderTree := hierarchypg.New(tx, logger, otel.Meter(hierarchypg.MeterName))
	reminderCustody := crmadapters.NewReminderCustodyPG(pool, tx)
	crmMembershipCustody := crmsubscribers.NewMembershipCustodySubscriber(crmjobs.NewCustodyRefresher(reminderCustody, reminderTree), logger)
	// ADR 0077: a deactivation's handover plan moves the leaver's leads and open tasks, and identity stores
	// each module's result; the one wiring the wired e2e proves (cmd/internal/bridges, LVR-I12).
	handover := bridges.NewHandoverSubscribers(pool, tx, reminderTree, logger)

	// Platform subscriber: identity.tenant_registered.v1 → init a zero-balance
	// LeadCredit row for the new tenant (BRD §6.2). Cross-module consumer of
	// the Identity `identity.events` topic; idempotent via natural-key precheck.
	platformCredits := platformadapters.NewLeadCreditRepository(pool, tx)
	platformTenantRegistered := platformsubscribers.NewTenantRegisteredIngestor(
		platformcommand.NewInitialiseLeadCreditsHandler(tx, platformCredits, time.Now), logger)

	// companysettings (ADR 0070): identity.tenant_registered.v1 -> seed version 1 of
	// the tenant's commerce policy through the normal path (history + policy_changed
	// event, so Orders and Inventory learn it too); the daily job re-announces every
	// stored version so a dead-lettered event cannot leave a replica stale for long.
	companysettingsRepo := companysettingsadapters.NewSettingsRepository(pool, tx)
	companysettingsTenantRegistered := companysettingssubscribers.NewTenantRegisteredSubscriber(
		companysettingscommand.NewSeedSettingsHandler(companysettingsRepo, time.Now), logger)
	companysettingsRepublish := companysettingscommand.NewRepublishHandler(companysettingsRepo, time.Now)
	companysettingsStoredTenants := companysettingsadapters.NewStoredTenantsLister(pool, tx)

	// Tasks module (Phase C.2 — BRD §6.8). Writes ride the shared
	// common.outbox; the single Watermill Forwarder relays them. Tasks
	// consumes CRM's call_logged + lead_converted events for follow-up
	// auto-creation and source auto-completion.
	tasksRepo := tasksadapters.NewWorkItemRepository(pool, tx)
	newWorkItemID := func() workitem.ID { return workitem.ID(ids.NewV7().String()) }
	tasksAutoCreateFromCallLog := taskscommand.NewAutoCreateFromCallLogHandler(tasksRepo, time.Now, newWorkItemID)
	tasksAutoCreateFollowUp := taskscommand.NewAutoCreateFollowUpHandler(tasksRepo, time.Now, newWorkItemID)
	tasksAutoComplete := taskscommand.NewAutoCompleteBySourceHandler(tasksRepo, time.Now)
	tasksMarkOverdue := taskscommand.NewMarkOverdueHandler(tasksRepo, time.Now)
	tasksCallLoggedSub := taskssubscribers.NewCallLoggedSubscriber(tasksAutoCreateFromCallLog, tasksAutoComplete, logger)
	tasksLeadConvertedSub := taskssubscribers.NewLeadConvertedSubscriber(tasksAutoCreateFollowUp, logger, time.Now)
	// ADR 0076 W7: a reassigned lead's open tasks move with it (crm.lead_assigned.v1).
	tasksLeadAssignedSub := taskssubscribers.NewLeadAssignedSubscriber(taskscommand.NewMoveLeadWorkItemsHandler(tasksRepo, tasksadapters.NewLeadOwnershipPG(pool, tx), time.Now), logger)
	// A Section 138 bounce asks the member who recorded it for the demand notice; a served notice
	// opens the payment window (orders.cheque_bounced.v1, orders.cheque_notice_sent.v1).
	tasksChequeSub := taskssubscribers.NewChequeSubscriber(taskscommand.NewAutoCreateChequeFollowUpHandler(tasksRepo, time.Now, newWorkItemID), tasksAutoComplete, logger)

	// Dispatch module (ADR 0063 — BRD §6.6). Consumes the Orders
	// `orders.order_packed.v1` event → mint a pending ConsignmentNote slot;
	// `orders.order_cancelled.v1` → fail the consignment (compensation).
	dispatchRepo := dispatchadapters.NewConsignmentNoteRepository(pool, tx)
	newConsignmentNoteID := func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }
	dispatchCreate := dispatchcommand.NewCreateConsignmentNoteHandler(tx, dispatchRepo, time.Now, newConsignmentNoteID)
	dispatchOrderPacked := dispatchsubscribers.NewOrderPackedIngestor(dispatchCreate, logger)
	dispatchOrderCancelled := dispatchsubscribers.NewOrderCancelledSubscriber(
		dispatchquery.NewGetConsignmentNoteByOrderHandler(dispatchRepo),
		dispatchcommand.NewMarkFailedHandler(dispatchRepo, time.Now),
		logger,
	)

	// Orders module saga subscribers (ADR 0063 §4 — BRD §6.4). The order
	// is dispatched by Dispatch's own transaction (ADR 0072), not by these
	// handlers:
	//   orders.order_packed.v1            → auto-invoice (packed → invoiced)
	//   dispatch.consignment_note_created → attach (links the note; no state change)
	//   dispatch.consignment_delivered    → attach + deliver (the order is already dispatched)
	//   orders.order_cancelled.v1         → cancellation-note compensation
	ordersOrderRepo := ordersadapters.NewOrderRepository(pool, tx)
	ordersInvoiceRepo := ordersadapters.NewInvoiceRepository(pool, tx)
	ordersCreditNoteRepo := ordersadapters.NewCreditNoteRepository(pool, tx)
	ordersAllocator := ordersadapters.NewInvoiceNumberAllocator(pool)
	newOrdersInvoiceID := func() invoice.ID { return invoice.ID(ids.NewV7().String()) }
	newOrdersCreditNoteID := func() creditnote.ID { return creditnote.ID(ids.NewV7().String()) }
	// The invoice is issued by an event that can arrive after a held batch's printed
	// month has ended, so it asks Inventory the same expiry question the pack asks.
	ordersStockGuard := bridges.HeldStockExpiry{Held: inventoryquery.NewOrderHoldExpiryHandler(
		inventoryadapters.NewStockMovementRepository(pool, tx),
		inventorysellability.NewResolver(inventoryadapters.NewPolicyReplicaRepository(pool, tx), time.Now))}
	// It also asks what invoicing needs of the parties (Identity's company, CRM's lead) and of the held
	// batches (an MRP): an imported record may miss a field (completeness).
	ordersInvoiceOrder := orderscommand.NewInvoiceOrderHandler(tx, ordersOrderRepo, ordersInvoiceRepo, ordersAllocator, orderscommand.InvoiceOrderDeps{
		Stock: ordersStockGuard, MRP: bridges.HeldStockMRP{Held: inventoryquery.NewOrderHoldMRPHandler(inventoryadapters.NewStockMovementRepository(pool, tx))},
		Parties: bridges.SupplyStates{Tenants: adapters.NewTenantRepository(pool, tx), Tx: tx}, Terms: ordersadapters.NewPolicyReplicaRepository(pool, tx),
	}, time.Now, newOrdersInvoiceID)
	ordersAttach := orderscommand.NewAttachConsignmentHandler(ordersOrderRepo)
	ordersDeliver := orderscommand.NewMarkOrderDeliveredHandler(ordersOrderRepo, time.Now)
	ordersMint := orderscommand.NewMintCreditNoteHandler(tx, ordersCreditNoteRepo, ordersInvoiceRepo, ordersOrderRepo, ordersAllocator, time.Now, newOrdersCreditNoteID)
	ordersCompensate := orderscommand.NewCompensateOrderCancellationHandler(ordersInvoiceRepo, ordersCreditNoteRepo, ordersMint)
	ordersAutoInvoiceSub := orderssubscribers.NewAutoInvoiceSubscriber(ordersInvoiceOrder, logger)
	ordersConsignmentCreatedSub := orderssubscribers.NewConsignmentCreatedSubscriber(ordersAttach, logger)
	ordersConsignmentDeliveredSub := orderssubscribers.NewConsignmentDeliveredSubscriber(ordersAttach, ordersDeliver, logger)
	ordersCancelCompensationSub := orderssubscribers.NewCancelCompensationSubscriber(ordersCompensate, logger)
	// companysettings.policy_changed.v1 -> Orders' replica of the company commerce
	// policy (ADR 0070): stored only when the version is newer, so replay is harmless.
	ordersPolicyReplica := ordersadapters.NewPolicyReplicaRepository(pool, tx)
	ordersPolicyChangedSub := orderssubscribers.NewPolicyChangedSubscriber(
		orderscommand.NewApplyPolicyHandler(tx, ordersPolicyReplica), logger)

	// Inventory true-hold reservation subscribers (ADR 0063 §4 — BRD §6.5).
	// Cross-module consumers of the Orders lifecycle keeping stock holds
	// honest (oversell prevention):
	//   orders.order_confirmed.v1 → reserve FEFO stock (guard: available)
	//   orders.order_cancelled.v1 → release the hold if still held
	// The hold is shipped (release + outbound) by Dispatch's own transaction when the
	// goods leave, not by an event (ADR 0072); the pack no longer touches stock.
	// The StockMovementRepository doubles as the ReservationLedger (the
	// outstanding-by-batch reads driving release).
	inventoryBatchRepo := inventoryadapters.NewBatchRepository(pool, tx)
	inventoryMovementRepo := inventoryadapters.NewStockMovementRepository(pool, tx)
	inventoryOutbox := inventoryadapters.NewOutboxEnqueuer()
	newStockMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	// The company expiry rule is read from the Inventory replica of the policy.
	inventoryPolicyReplica := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	inventoryWindow := inventorysellability.NewResolver(inventoryPolicyReplica, time.Now)
	inventoryReserve := inventorycommand.NewReserveOrderStockHandler(tx, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, inventoryOutbox, inventoryWindow, time.Now, newStockMovementID)
	inventoryRelease := inventorycommand.NewReleaseOrderStockHandler(tx, inventoryBatchRepo, inventoryMovementRepo, inventoryMovementRepo, time.Now, newStockMovementID)
	inventoryReserveSub := inventorysubscribers.NewReserveStockSubscriber(inventoryReserve, logger)
	inventoryReleaseSub := inventorysubscribers.NewReleaseStockSubscriber(inventoryRelease, logger)
	// companysettings.policy_changed.v1 -> Inventory's replica of the company
	// commerce policy (ADR 0070): stored only when the version is newer.
	inventoryRescanEnqueuer := &riverRescanEnqueuer{}
	inventoryAlertScanner := inventoryjobs.NewScanner(inventoryadapters.NewAlertScanRepository(pool, tx), inventoryWindow, logger, time.Now)
	inventoryPolicyChangedSub := inventorysubscribers.NewPolicyChangedSubscriber(
		inventorycommand.NewApplyPolicyHandler(tx, inventoryPolicyReplica), logger).WithExpiryRescan(inventoryRescanEnqueuer)
	// companysettings.policy_changed.v1 -> Purchase's own replica of the company commerce policy (its
	// receipt and bill tolerances; ADR 0070 D6, addendum G4): stored only when the version is newer.
	purchasePolicyChangedSub := purchasesubscribers.NewPolicyChangedSubscriber(
		purchasecommand.NewApplyPolicyHandler(tx, purchaseadapters.NewPolicyReplicaRepository(pool, tx)), logger)
	// identity.members_imported.v1 / identity.member_import_refused.v1 -> the import log (ADR 0080): one
	// line per import, each chunk counted once (the chunk ledger). Later kinds add their pair here.
	importLog := importsadapters.NewImportLogRepository(pool, tx)
	importsIdentityChunksSub := importssubscribers.NewIdentityChunksSubscriber(
		importscommand.NewRecordChunkHandler(tx, importLog, importLog), logger)
	// purchase.suppliers_imported.v1 -> the import log (ADR 0081): a supplier import's committed chunks and
	// inbox retries.
	importsPurchaseChunksSub := importssubscribers.NewPurchaseChunksSubscriber(
		importscommand.NewRecordChunkHandler(tx, importLog, importLog), logger)
	// inventory.products_imported.v1 / inventory.batches_imported.v1 -> the same import log.
	importsInventoryChunksSub := importssubscribers.NewInventoryChunksSubscriber(
		importscommand.NewRecordChunkHandler(tx, importLog, importLog), logger)
	// orders.customer_accounts_imported.v1 / orders.opening_bills_imported.v1 -> the same log line (ADR 0081).
	importsOrdersChunksSub := importssubscribers.NewOrdersChunksSubscriber(
		importscommand.NewRecordChunkHandler(tx, importLog, importLog), logger)

	// Notifications module (BRD §6.9 — subscriber-decides fan-out). Cross-module
	// consumers map source events → recipient notifications:
	//   crm.lead_assigned.v1        → new assignee
	//   tasks.work_item_created.v1  → new task assignee
	//   tasks.work_item_overdue.v1  → task assignee (cron-sourced)
	//   orders.order_confirmed.v1   → order confirmer
	notificationsRepo := notificationsadapters.NewNotificationRepository(pool, tx)
	newNotificationID := func() notification.ID { return notification.ID(ids.NewV7().String()) }
	notificationsCreate := notificationscommand.NewCreateNotificationHandler(notificationsRepo, time.Now, newNotificationID)
	notificationsLeadAssignedSub := notificationssubscribers.NewLeadAssignedSubscriber(notificationsCreate, logger)
	notificationsWorkItemCreatedSub := notificationssubscribers.NewWorkItemCreatedSubscriber(notificationsCreate, logger)
	notificationsWorkItemOverdueSub := notificationssubscribers.NewWorkItemOverdueSubscriber(notificationsCreate, logger)
	notificationsOrderConfirmedSub := notificationssubscribers.NewOrderConfirmedSubscriber(notificationsCreate, logger)
	//   orders.target_plan_set.v1   → the member whose target it is
	notificationsTargetSetSub := notificationssubscribers.NewTargetSetSubscriber(notificationsCreate, logger)
	// Stock alerts (expiring soon, expired on hand, below reorder) go to the people who
	// manage stock: the company administrators and the holders of inventory.stock.manage,
	// resolved through an Identity read bound here (Notifications cannot read the identity schema).
	notificationsStockAlertSub := notificationssubscribers.NewStockAlertSubscriber(notificationsCreate,
		stockAlertRecipients{holders: adapters.NewPermissionHolderReader(pool, tx)}, logger)
	// Discount and write-off approvals (design 2026-11-29): a new request goes to the nearest member
	// above the requester who may decide it (the reporting tree walked up, the holders of the kind's
	// approving permission with their ranks, the company's limits); a decision goes to the requester.
	notificationsApprovalSub := notificationssubscribers.NewApprovalSubscriber(notificationsCreate, bridges.Approvers{
		Tree: reminderTree, Holders: adapters.NewPermissionHolderReader(pool, tx), Policy: ordersPolicyReplica,
	}, logger)
	// Sign-in email notices (ADR 0078): the member whose email changed or whose request was denied;
	// a new request to everyone who may decide it (the company's administrators above the
	// requester, or LeadKart staff; in LeadKart's own tenant only its super users), resolved
	// through Identity reads bound here.
	emailChangeHolders := adapters.NewPermissionHolderReader(pool, tx)
	notificationsEmailChangeSub := notificationssubscribers.NewEmailChangeSubscriber(notificationsCreate, bridges.EmailChangeApprovers{
		Holders: emailChangeHolders, Tenants: adapters.NewTenantRepository(pool, tx), SuperUsers: emailChangeHolders,
	}, logger)
	// Receivable alerts (invoice due soon, overdue, a bounced cheque) go to accounts and to the
	// member who owns the customer lead: an Identity read and a CRM read, both bound here.
	notificationsReceivableAlertSub := notificationssubscribers.NewReceivableAlertSubscriber(notificationsCreate,
		receivableAlertRecipients{holders: adapters.NewPermissionHolderReader(pool, tx), leads: bridges.LeadOwner{Tx: tx}}, logger)
	// Purchase alerts (the daily scan): a late order to the readers of purchase orders, a bill coming due
	// to the readers of supplier payments (and the company administrators).
	notificationsPurchaseAlertSub := notificationssubscribers.NewPurchaseAlertSubscriber(notificationsCreate,
		purchaseAlertRecipients{holders: adapters.NewPermissionHolderReader(pool, tx)}, logger)

	router, err := messaging.NewRouter(messaging.Deps{
		Subscriber:       pubsub,
		Publisher:        pubsub,
		Logger:           logger,
		IdempotencyInbox: messaging.NewIdempotentReceiver(pool),
		AuditWriter:      audit.NewWriter(pool, logger, time.Now),
		DeadLetters:      messaging.NewDeadLetterWriter(pool, logger, time.Now),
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

	// Gather every module's typed handlers. CRM consumes the Platform
	// lead-purchased event + its own call-logged event (callback reminders);
	// Platform consumes the Identity tenant-registered event.
	cqrsHandlers := subscribers.Handlers(subWiring.Families, subWiring.StampCache, logger, time.Now)
	cqrsHandlers = append(cqrsHandlers, subscribers.HandoverResultHandlers(handover.Results)...)
	cqrsHandlers = append(cqrsHandlers, crmsubscribers.Handlers(crmIngest, crmCallback, crmMembershipCustody, handover.CRM)...)
	cqrsHandlers = append(cqrsHandlers, platformsubscribers.Handlers(platformTenantRegistered)...)
	cqrsHandlers = append(cqrsHandlers, companysettingssubscribers.Handlers(companysettingsTenantRegistered)...)
	cqrsHandlers = append(cqrsHandlers, taskssubscribers.Handlers(tasksCallLoggedSub, tasksLeadConvertedSub, tasksLeadAssignedSub, handover.Tasks)...)
	cqrsHandlers = append(cqrsHandlers, taskssubscribers.ChequeHandlers(tasksChequeSub)...)
	cqrsHandlers = append(cqrsHandlers, dispatchsubscribers.Handlers(dispatchOrderPacked, dispatchOrderCancelled)...)
	cqrsHandlers = append(cqrsHandlers, orderssubscribers.Handlers(ordersAutoInvoiceSub, ordersConsignmentCreatedSub, ordersConsignmentDeliveredSub, ordersCancelCompensationSub, ordersPolicyChangedSub)...)
	cqrsHandlers = append(cqrsHandlers, inventorysubscribers.Handlers(inventoryReserveSub, inventoryReleaseSub, inventoryPolicyChangedSub)...)
	cqrsHandlers = append(cqrsHandlers, purchasesubscribers.Handlers(purchasePolicyChangedSub)...)
	cqrsHandlers = append(cqrsHandlers, importssubscribers.Handlers(importsIdentityChunksSub)...)
	cqrsHandlers = append(cqrsHandlers, importssubscribers.PurchaseHandlers(importsPurchaseChunksSub)...)
	cqrsHandlers = append(cqrsHandlers, importssubscribers.InventoryHandlers(importsInventoryChunksSub)...)
	cqrsHandlers = append(cqrsHandlers, importssubscribers.OrdersHandlers(importsOrdersChunksSub)...)
	cqrsHandlers = append(cqrsHandlers, notificationssubscribers.Handlers(notificationsLeadAssignedSub, notificationsWorkItemCreatedSub, notificationsWorkItemOverdueSub, notificationsOrderConfirmedSub, notificationsStockAlertSub, notificationssubscribers.NewMemberHandoverSubscriber(notificationsCreate, logger), notificationsTargetSetSub, notificationsApprovalSub,
		notificationsEmailChangeSub)...)
	cqrsHandlers = append(cqrsHandlers, notificationssubscribers.ReceivableAlertHandlers(notificationsReceivableAlertSub)...)
	cqrsHandlers = append(cqrsHandlers, notificationssubscribers.PurchaseAlertHandlers(notificationsPurchaseAlertSub)...)
	cqrsHandlers = append(cqrsHandlers, notificationssubscribers.MembersImportedHandlers(notificationssubscribers.NewMembersImportedSubscriber(notificationsCreate, logger))...)
	// One device per login (ADR 0079 amendment fix round 1): a sign-in that ends the login's earlier
	// session tells that company's admins and the member's manager; no other company.
	signedInElsewhere := bridges.SignedInElsewhere{
		Memberships: adapters.NewMembershipRepository(pool, tx),
		Persons:     adapters.NewPersonRepository(pool, tx),
		Holders:     adapters.NewPermissionHolderReader(pool, tx),
	}
	cqrsHandlers = append(cqrsHandlers, notificationssubscribers.SignedInElsewhereHandlers(
		notificationssubscribers.NewSignedInElsewhereSubscriber(notificationsCreate, signedInElsewhere, logger))...)
	for _, h := range cqrsHandlers {
		if err := router.AddCqrsHandler(eventProcessor, h); err != nil {
			return fmt.Errorf("register cqrs handler: %w", err)
		}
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
	// CRM mature-lead daily scan (BRD §4.7) — flags converted leads
	// with no reorder activity in the configured window.
	if err := river.AddWorkerSafely(workers, crmjobs.NewMatureLeadScanWorker(
		crmMatureScanner, crmCreateReminder, logger, time.Now,
	).WithCustody(reminderTree)); err != nil {
		return fmt.Errorf("register crm mature-lead scan worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, crmjobs.NewReminderCustodyWorker(
		reminderCustody, reminderTree, logger,
	)); err != nil {
		return fmt.Errorf("register crm reminder custody worker: %w", err)
	}
	// Inventory expiry + reorder daily scans (BRD §6.5) — emit alert events
	// for batches nearing expiry / products below reorder level.
	inventoryAlertScan := inventoryadapters.NewAlertScanRepository(pool, tx)
	if err := river.AddWorkerSafely(workers, inventoryjobs.NewExpiryScanWorker(inventoryAlertScan, inventoryWindow, logger, time.Now)); err != nil {
		return fmt.Errorf("register inventory expiry scan worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, inventoryjobs.NewExpiryRescanWorker(inventoryAlertScanner)); err != nil {
		return fmt.Errorf("register inventory expiry rescan worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, inventoryjobs.NewReorderScanWorker(inventoryAlertScan, inventoryWindow, logger, time.Now)); err != nil {
		return fmt.Errorf("register inventory reorder scan worker: %w", err)
	}
	// Orders: the receivable scan raises the due-soon and overdue alerts (design invoice-due-dates).
	if err := river.AddWorkerSafely(workers, ordersjobs.NewReceivableScanWorker(ordersadapters.NewReceivableScanRepository(pool, tx), ordersPolicyReplica, logger, time.Now)); err != nil {
		return fmt.Errorf("register orders receivable scan worker: %w", err)
	}
	// companysettings: daily republish of every stored commerce policy (ADR 0070).
	if err := river.AddWorkerSafely(workers, companysettingsjobs.NewRepublishWorker(companysettingsStoredTenants, companysettingsRepublish, logger)); err != nil {
		return fmt.Errorf("register companysettings republish worker: %w", err)
	}
	// Identity: purge dead rows of the phantom failed-login counter (ADR 0068 D12).
	// The repository is built with the same server secret the API uses, but the
	// purge never touches a key; it deletes by age.
	phantomLockout := adapters.NewPhantomLockoutRepository(pool, tx, []byte(cfg.JWT.SigningKey))
	// A handler attempt that timed out is dead-lettered after one retry; this delivers it
	// again, off the lane (bounded, with backoff; review G2b H1).
	if err := river.AddWorkerSafely(workers, jobs.NewDeadLetterReplayWorker(messaging.NewDeadLetterReplayer(pool, logger, messaging.ReplaySafeHandlerNames(cqrsHandlers)), logger, time.Now)); err != nil {
		return fmt.Errorf("register dead letter replay worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, identityjobs.NewLoginPhantomPurgeWorker(phantomLockout, logger, time.Now)); err != nil {
		return fmt.Errorf("register login phantom purge worker: %w", err)
	}
	// Purchase daily scan: orders past their expected date, bills coming due (one alert a day each).
	if err := river.AddWorkerSafely(workers, purchasejobs.NewDueScanWorker(purchaseadapters.NewDueScanRepository(pool, tx), logger, time.Now)); err != nil {
		return fmt.Errorf("register purchase due scan worker: %w", err)
	}
	// Tasks module river job (Phase C.2 — BRD §6.8): the overdue scan. Finished work items are kept.
	if err := river.AddWorkerSafely(workers, tasksjobs.NewOverdueScanWorker(tasksRepo, tasksMarkOverdue, logger, time.Now)); err != nil {
		return fmt.Errorf("register tasks overdue scan worker: %w", err)
	}
	periodics := []*river.PeriodicJob{
		jobs.DeadLetterReplayPeriodicJob(),
		river.NewPeriodicJob(
			river.PeriodicInterval(identityjobs.LoginPhantomPurgeInterval),
			func() (river.JobArgs, *river.InsertOpts) {
				return identityjobs.LoginPhantomPurgeJob{}, nil
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		),
		river.NewPeriodicJob(
			river.PeriodicInterval(crmjobs.MatureLeadScanInterval),
			func() (river.JobArgs, *river.InsertOpts) {
				return crmjobs.MatureLeadScanJob{}, nil
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		),
		river.NewPeriodicJob(
			river.PeriodicInterval(crmjobs.ReminderCustodyInterval),
			func() (river.JobArgs, *river.InsertOpts) {
				return crmjobs.ReminderCustodyJob{}, nil
			},
			&river.PeriodicJobOpts{RunOnStart: true},
		),
		// 00:30 at the market default offset, and at worker start; the ledger makes a re-run a no-op.
		inventoryjobs.ExpiryPeriodicJob(),
		inventoryjobs.ReorderPeriodicJob(),
		ordersjobs.ReceivableScanPeriodicJob(),
		purchasejobs.DuePeriodicJob(),
		companysettingsjobs.PeriodicJob(),
		river.NewPeriodicJob(
			river.PeriodicInterval(tasksjobs.OverdueScanInterval),
			func() (river.JobArgs, *river.InsertOpts) {
				return tasksjobs.OverdueScanJob{}, nil
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		),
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

	inventoryRescanEnqueuer.client = riverClient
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

// subscriberWiring groups the repos + cache facade the cmd/worker
// subscribers need. Constructed inside the worker process — distinct
// from cmd/api's identityWiring which carries Issuer + StampValidator
// (request-path concerns the worker doesn't have).
type subscriberWiring struct {
	Persons    *adapters.PersonRepository
	Families   *adapters.RefreshTokenFamilyRepository
	StampCache *adapters.SecurityStampCache
}

// buildSubscriberWiring constructs the minimal wiring set the
// subscriber-side of Identity needs. Tests can call this directly with
// a testcontainers pool + miniredis-backed HybridCache.
func buildSubscriberWiring(pool *pgxpool.Pool, hybridCache *cache.HybridCache) subscriberWiring {
	tx := pg.NewTransactor(pool)
	persons := adapters.NewPersonRepository(pool, tx)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	stampCache := adapters.NewSecurityStampCache(hybridCache, adapters.NewLoginRepository(pool, tx))
	return subscriberWiring{
		Persons:    persons,
		Families:   families,
		StampCache: stampCache,
	}
}

// stockAlertRecipients binds the Notifications port of the stock alert addressees
// to the Identity read of who holds a permission.
type stockAlertRecipients struct {
	holders *adapters.PermissionHolderReader
}

func (r stockAlertRecipients) StockAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return r.holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Inventory.Stock.Manage})
}

// receivableAlertRecipients binds the Notifications port of the receivable alert addressees to the
// Identity read of who holds the receivables permissions and the CRM read of who owns a lead.
type receivableAlertRecipients struct {
	holders *adapters.PermissionHolderReader
	leads   bridges.LeadOwner
}

func (r receivableAlertRecipients) AccountsRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return r.holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Orders.Credit.Manage, p.Orders.Cheques.Reconcile})
}

func (r receivableAlertRecipients) LeadOwner(ctx context.Context, tenantID tenant.ID, leadID string) (membership.ID, bool, error) {
	return r.leads.OwnerOf(ctx, tenantID, leadID)
}

// purchaseAlertRecipients binds the Notifications port of the purchase alert addressees to the Identity
// read of who holds a permission.
type purchaseAlertRecipients struct {
	holders *adapters.PermissionHolderReader
}

func (r purchaseAlertRecipients) OrderAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return r.holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Purchase.Orders.Read})
}

func (r purchaseAlertRecipients) PaymentAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return r.holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Purchase.Payments.Read})
}

// riverRescanEnqueuer enqueues the per-tenant expiry rescan on the River client,
// which exists only after the subscribers are built (it is set before the router runs).
type riverRescanEnqueuer struct {
	client *jobs.Client
}

func (e *riverRescanEnqueuer) EnqueueExpiryRescan(ctx context.Context, tenantID uuid.UUID) error {
	if e.client == nil {
		return errors.New("river client not ready")
	}
	if _, err := e.client.Insert(ctx, inventoryjobs.ExpiryRescanJob{TenantID: tenantID.String()}, nil); err != nil {
		return fmt.Errorf("insert expiry rescan job: %w", err)
	}
	return nil
}
