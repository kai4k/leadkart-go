// tasks_hierarchy_bridge.go — composition-root adapters that bind the
// Tasks app/-side interfaces (command.HierarchyReader,
// command.MembershipReader, query.HierarchyReader) to the existing
// identity-side membership repository per ADR 0047 boundary discipline.
//
// The Tasks module declares the interfaces in its own command/ +
// query/ packages so handler tests can mock them; the composition
// root binds them to real implementations here without exposing
// identity-adapter types to the Tasks module.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy/hierarchypg"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// tasksHierarchyAdapter answers the Tasks-side HierarchyReader interfaces
// (command and query) from the shared reporting-tree reader (common/hierarchy/hierarchypg,
// ADR 0076). Tasks wants the ACTIVE members of the subtree: a work item may only
// be handed to a living subordinate. The walk itself now passes through inactive
// members, so a report under a member who has left stays reachable (N-3), and it
// is cycle- and depth-guarded (N-2).
//
// Returns the actor itself + every active subordinate (transitively). Empty
// slice when the actor membership doesn't exist in the tenant or has left.
// ADR 0076 Phase B moves Tasks onto the full leadscope resolver.
type tasksHierarchyAdapter struct {
	tree hierarchy.Reader
}

func newTasksHierarchyAdapter(pool *pgxpool.Pool, tx *pg.Transactor) *tasksHierarchyAdapter {
	_ = pool // the transactor owns the pool; kept so wiring reads like its siblings
	return &tasksHierarchyAdapter{tree: newProductionHierarchyReader(tx)}
}

// newProductionHierarchyReader is the one construction of the tree reader the running API
// uses: slog's default logger and the global OpenTelemetry meter.
func newProductionHierarchyReader(tx *pg.Transactor) *hierarchypg.Reader {
	return hierarchypg.New(tx, slog.Default(), otel.Meter(hierarchypg.MeterName))
}

// ListSubordinateMembershipIDs satisfies the Tasks-side
// HierarchyReader interfaces.
func (a *tasksHierarchyAdapter) ListSubordinateMembershipIDs(ctx context.Context, tenantID tenant.ID, membershipID string) ([]string, error) {
	nodes, err := a.tree.Subtree(ctx, tenancy.ID(tenantID), membershipID)
	if err != nil {
		return nil, fmt.Errorf("tasks hierarchy: %w", err)
	}
	if len(nodes) == 0 || !nodes[0].Active {
		return nil, nil // the actor does not exist or has left: nobody is visible from them
	}
	return hierarchy.ActiveIDs(nodes), nil
}

// tasksMembershipAdapter is the lightweight active-membership probe
// satisfying Tasks-side MembershipReader. Single-row SELECT against
// identity.tenant_memberships scoped by RLS.
type tasksMembershipAdapter struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
}

func newTasksMembershipAdapter(pool *pgxpool.Pool, tx *pg.Transactor) *tasksMembershipAdapter {
	return &tasksMembershipAdapter{pool: pool, tx: tx}
}

const tasksMembershipExistsSQL = `
SELECT 1
FROM   identity.tenant_memberships
WHERE  tenant_id = $1
  AND  id = $2
  AND  status = 'active'
LIMIT  1
`

// ExistsActiveInTenant satisfies the Tasks-side MembershipReader
// interface.
func (a *tasksMembershipAdapter) ExistsActiveInTenant(ctx context.Context, tenantID tenant.ID, membershipID string) (bool, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return false, fmt.Errorf("tasks membership: parse tenant id %q: %w", tenantID, err)
	}
	mid, err := uuid.Parse(membershipID)
	if err != nil {
		return false, fmt.Errorf("tasks membership: parse membership id %q: %w", membershipID, err)
	}
	var found bool
	err = a.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		var n int
		err := tx.QueryRow(ctx, tasksMembershipExistsSQL,
			pgtype.UUID{Bytes: tid, Valid: true},
			pgtype.UUID{Bytes: mid, Valid: true}).Scan(&n)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("tasks membership: query: %w", err)
		}
		found = n == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return found, nil
}
