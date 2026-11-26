// dispatch_scope_bridge.go — the composition-root read that lets Dispatch bind its note list to a
// caller's orders scope (C-3, ADR 0076 N-9): which orders belong to a set of leads. The orders are
// Orders' data and Dispatch may not read its schema, so the read lives here, beside the other lead
// bridges.
package main

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"
)

// ordersOfLeads answers dispatchquery.OrderLister from orders.orders, served by
// idx_orders_orders_tenant_lead_created (tenant, customer lead).
type ordersOfLeads struct {
	tx *pg.Transactor
}

var _ dispatchquery.OrderLister = ordersOfLeads{}

const orderIDsOfLeadsSQL = `
SELECT id
FROM   orders.orders
WHERE  tenant_id = $1
  AND  customer_lead_id = ANY($2::uuid[])
`

// OrderIDsOfLeads satisfies dispatchquery.OrderLister.
func (o ordersOfLeads) OrderIDsOfLeads(ctx context.Context, tenantID tenancy.ID, leadIDs []string) ([]string, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("orders of leads: parse tenant id %q: %w", tenantID, err)
	}
	leads := make([]pgtype.UUID, 0, len(leadIDs))
	for _, s := range leadIDs {
		id, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("orders of leads: parse lead id %q: %w", s, perr)
		}
		leads = append(leads, pgtype.UUID{Bytes: id, Valid: true})
	}
	out := []string{}
	err = o.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, orderIDsOfLeadsSQL, pgtype.UUID{Bytes: tid, Valid: true}, leads)
		if qerr != nil {
			return fmt.Errorf("orders of leads: query: %w", qerr)
		}
		defer rows.Close()
		for rows.Next() {
			var id pgtype.UUID
			if serr := rows.Scan(&id); serr != nil {
				return fmt.Errorf("orders of leads: scan: %w", serr)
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
