// tasks_hierarchy_bridge.go — the one construction of the reporting-tree reader the running API
// uses. Tasks' membership probe binds to it through cmd/internal/bridges.TaskMembers, the adapter the
// worker wires too (LVR-M10), so neither binary keeps a copy of its own.
package main

import (
	"log/slog"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// newProductionHierarchyReader is the one construction of the tree reader the running API
// uses: slog's default logger and the global OpenTelemetry meter (identity/adapters
// ReportingTreePG, ADR 0076). The work-item scope resolves through it; it passes through inactive
// members (N-3) and is cycle- and depth-guarded (N-2).
func newProductionHierarchyReader(tx *pg.Transactor) *identityadapters.ReportingTreePG {
	return identityadapters.NewReportingTreePG(tx, slog.Default(), otel.Meter(identityadapters.ReportingTreeMeterName))
}
