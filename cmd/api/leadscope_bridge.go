// leadscope_bridge.go — composition-root adapters that bind the shared lead-scope
// rule (common/leadscope, ADR 0075) to the data it needs from other modules:
// who reports to whom (Identity) and which member each lead is assigned to (CRM).
// A module may not read another module's schema, so the reads live here, at the
// composition root, like the Tasks hierarchy bridge they reuse.
package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy/hierarchypg"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
)

// The team tier of every lead scope reads the reporting tree through the shared
// hierarchypg.Reader (internal/common/hierarchy/hierarchypg, shared with cmd/worker), which
// satisfies leadscope.TeamReader directly.
var _ leadscope.TeamReader = (*hierarchypg.Reader)(nil)

// crmLeadAssignments answers leadscope.LeadSource from the current assignee
// recorded on crm.crm_leads (tenant-scoped transaction, so RLS binds too).
type crmLeadAssignments struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
}

var _ leadscope.LeadSource = (*crmLeadAssignments)(nil)

func newCrmLeadAssignments(pool *pgxpool.Pool, tx *pg.Transactor) *crmLeadAssignments {
	return &crmLeadAssignments{pool: pool, tx: tx}
}

const crmLeadIDsAssignedToSQL = `
SELECT id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  assignee_membership_id = ANY($2::uuid[])
`

const crmLeadAssigneeSQL = `
SELECT assignee_membership_id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  id = $2
`

// LeadIDsAssignedTo satisfies leadscope.LeadSource.
func (a *crmLeadAssignments) LeadIDsAssignedTo(ctx context.Context, tenantID tenancy.ID, members []string) ([]string, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("lead assignments: parse tenant id %q: %w", tenantID, err)
	}
	ms := make([]pgtype.UUID, 0, len(members))
	for _, m := range members {
		mid, perr := uuid.Parse(m)
		if perr != nil {
			return nil, fmt.Errorf("lead assignments: parse member id %q: %w", m, perr)
		}
		ms = append(ms, pgtype.UUID{Bytes: mid, Valid: true})
	}
	out := []string{}
	err = a.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, crmLeadIDsAssignedToSQL, pgtype.UUID{Bytes: tid, Valid: true}, ms)
		if qerr != nil {
			return fmt.Errorf("lead assignments: query: %w", qerr)
		}
		defer rows.Close()
		for rows.Next() {
			var id pgtype.UUID
			if serr := rows.Scan(&id); serr != nil {
				return fmt.Errorf("lead assignments: scan: %w", serr)
			}
			out = append(out, uuid.UUID(id.Bytes).String())
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// orderLeadLookup answers dispatchapp.OrderLeadResolver from orders.orders (ADR 0076 N-9: a
// consignment note follows its order's lead scope). Dispatch may not read the Orders
// schema, so the composition root does.
type orderLeadLookup struct {
	tx *pg.Transactor
}

var _ dispatchapp.OrderLeadResolver = orderLeadLookup{}

const orderLeadSQL = `
SELECT customer_lead_id
FROM   orders.orders
WHERE  tenant_id = $1
  AND  id = $2
`

// LeadOfOrder satisfies dispatchapp.OrderLeadResolver.
func (l orderLeadLookup) LeadOfOrder(ctx context.Context, tenantID tenancy.ID, orderID string) (string, bool, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return "", false, fmt.Errorf("order leads: parse tenant id %q: %w", tenantID, err)
	}
	oid, err := uuid.Parse(orderID)
	if err != nil {
		return "", false, fmt.Errorf("order leads: parse order id %q: %w", orderID, err)
	}
	var lead string
	found := false
	err = l.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var id pgtype.UUID
		qerr := tx.QueryRow(ctx, orderLeadSQL, pgtype.UUID{Bytes: tid, Valid: true}, pgtype.UUID{Bytes: oid, Valid: true}).Scan(&id)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return fmt.Errorf("order leads: query: %w", qerr)
		}
		lead, found = uuid.UUID(id.Bytes).String(), id.Valid
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return lead, found, nil
}

// AssigneeOf satisfies leadscope.LeadSource.
func (a *crmLeadAssignments) AssigneeOf(ctx context.Context, tenantID tenancy.ID, leadID string) (string, bool, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return "", false, fmt.Errorf("lead assignments: parse tenant id %q: %w", tenantID, err)
	}
	lid, err := uuid.Parse(leadID)
	if err != nil {
		return "", false, fmt.Errorf("lead assignments: parse lead id %q: %w", leadID, err)
	}
	var assignee string
	found := false
	err = a.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var id pgtype.UUID
		qerr := tx.QueryRow(ctx, crmLeadAssigneeSQL, pgtype.UUID{Bytes: tid, Valid: true}, pgtype.UUID{Bytes: lid, Valid: true}).Scan(&id)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil // a lead that does not exist: not found, and nobody's scope covers it
		}
		if qerr != nil {
			return fmt.Errorf("lead assignments: query: %w", qerr)
		}
		found = true
		if id.Valid {
			assignee = uuid.UUID(id.Bytes).String()
		}
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return assignee, found, nil
}
