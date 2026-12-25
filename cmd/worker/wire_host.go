// wire_host.go — what every module's worker wiring shares (hostDeps) and what each hands back to the
// host (moduleWiring): its typed event handlers and its periodic jobs. Each module registers its river
// workers on the host's set as it wires them.
package main

import (
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/riverqueue/river"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// hostDeps is what the worker host hands every module's wiring (wire_<module>.go): the one pool and
// its transactor, the clock, the logger, the hybrid cache, and the one reporting-tree reader the
// subscribers and jobs that walk the tree share.
type hostDeps struct {
	Pool  *pg.Pool
	Tx    *pg.Transactor
	Now   func() time.Time
	Log   *slog.Logger
	Cache *cache.HybridCache
	Tree  *identityadapters.ReportingTreePG
	// HeldRows is every per-row import kind's HeldRowReader, bound to the imports module's inbox.
	HeldRows bridges.HeldRows
	// ExportFiles is the exports bucket; only the worker process sets a real one.
	ExportFiles exportsjobs.FilePutter
	// Documents and Files are what the documents pre-render prints with; unset, its calls fail.
	Documents config.DocumentsConfig
	Files     documentsapp.ObjectStore
}

// newHostDeps builds the host dependencies over one pool: its transactor is the one every module's
// repositories join, and the tree reader is built once on it.
func newHostDeps(pool *pg.Pool, hybridCache *cache.HybridCache, log *slog.Logger, now func() time.Time) hostDeps {
	tx := pg.NewTransactor(pool)
	return hostDeps{
		Pool: pool, Tx: tx, Now: now, Log: log, Cache: hybridCache,
		Tree:     identityadapters.NewReportingTreePG(tx, log, otel.Meter(identityadapters.ReportingTreeMeterName)),
		HeldRows: bridges.NewHeldRows(tx), ExportFiles: objectstore.Unconfigured{},
	}
}

// moduleWiring is what one module's worker wiring hands the host: its typed event handlers, registered
// on the router, and its periodic jobs, scheduled on the river client, and its saga stall counters.
type moduleWiring struct {
	handlers  []cqrs.EventHandler
	periodics []*river.PeriodicJob
	// stalls are the module's saga stall counters by saga name (leadkart.saga.stalled); the host merges
	// every module's and registers the one gauge.
	stalls map[string]messaging.StallCounter
	// bind gives the module the river client, which exists only after the workers are registered.
	bind func(*jobs.Client)
}

// wireModules wires every module's worker side in the order the router registers their handlers. The
// leaver hand-over (ADR 0077) spans Identity, CRM and Tasks: it is built once here and each module
// takes its part. signingKey is the server secret Identity's phantom lockout repository is built with.
func wireModules(deps hostDeps, workers *river.Workers, signingKey string) ([]moduleWiring, *riverRescanEnqueuer, error) {
	// ADR 0077: a deactivation's handover plan moves the leaver's leads and open tasks, and identity stores
	// each module's result; the one wiring the wired http proves (internal/host/bridges, LVR-I12).
	handover := bridges.NewHandoverSubscribers(deps.Tx, deps.Tree, deps.Log)
	identity, err := wireIdentity(deps, workers, signingKey, handover.Results)
	if err != nil {
		return nil, nil, err
	}
	crm, err := wireCrm(deps, workers, handover.CRM)
	if err != nil {
		return nil, nil, err
	}
	companySettings, err := wireCompanySettings(deps, workers)
	if err != nil {
		return nil, nil, err
	}
	tasks, err := wireTasks(deps, workers, handover.Tasks)
	if err != nil {
		return nil, nil, err
	}
	orders, err := wireOrders(deps, workers)
	if err != nil {
		return nil, nil, err
	}
	inventory, rescan, err := wireInventory(deps, workers)
	if err != nil {
		return nil, nil, err
	}
	purchase, err := wirePurchase(deps, workers)
	if err != nil {
		return nil, nil, err
	}
	exports, err := wireExports(deps, workers)
	if err != nil {
		return nil, nil, err
	}
	documents, err := wireDocuments(deps)
	if err != nil {
		return nil, nil, err
	}
	people, err := wirePeople(deps, workers)
	if err != nil {
		return nil, nil, err
	}
	return []moduleWiring{
		identity, crm, wirePlatform(deps), companySettings, tasks, wireDispatch(deps), orders, inventory, purchase,
		wireImports(deps), wireNotifications(deps), exports, documents, wireAnalytics(deps), people,
	}, rescan, nil
}
