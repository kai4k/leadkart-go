// tasks_hierarchy_bridge.go — composition-root adapter that binds the
// Tasks app/-side command.MembershipReader to the identity-side
// membership table per ADR 0047 boundary discipline, and the one
// construction of the reporting-tree reader the running API uses.
//
// The Tasks module declares the interface in its own command/ package
// so handler tests can mock it; the composition root binds it to a
// real implementation here without exposing identity-adapter types to
// the Tasks module.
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

	"github.com/leadkart/leadkart-go/internal/common/hierarchy/hierarchypg"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// newProductionHierarchyReader is the one construction of the tree reader the running API
// uses: slog's default logger and the global OpenTelemetry meter (common/hierarchy/hierarchypg,
// ADR 0076). The work-item scope resolves through it; it passes through inactive members
// (N-3) and is cycle- and depth-guarded (N-2).
func newProductionHierarchyReader(tx *pg.Transactor) *hierarchypg.Reader {
	return hierarchypg.New(tx, slog.Default(), otel.Meter(hierarchypg.MeterName))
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
