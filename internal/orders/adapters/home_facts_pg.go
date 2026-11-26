// home_facts_pg.go — the Orders side of the Home summary (web contract A-1): what this
// module states about its own orders, as [homefacts.OrdersFacts]. Every read is one
// bounded statement in one tenant transaction (RLS binds as well as the tenant_id
// predicate); the lead restriction is the caller's scope, decided by the Home.

package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
)

// HomeFacts is the pgx/sqlc-backed [homefacts.OrdersFacts].
type HomeFacts struct {
	tx       *pg.Transactor
	q        *db.Queries
	policies *PolicyReplicaRepository
}

var _ homefacts.OrdersFacts = (*HomeFacts)(nil)

// NewHomeFacts wires the reader.
func NewHomeFacts(pool *pgxpool.Pool, tx *pg.Transactor) *HomeFacts {
	return &HomeFacts{tx: tx, q: db.New(pool), policies: NewPolicyReplicaRepository(pool, tx)}
}

// BusinessOffsetMinutes satisfies [homefacts.OrdersFacts]: the company's business-day
// offset, from the replica of its commerce policy (the defaults when none is stored).
func (h *HomeFacts) BusinessOffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error) {
	v, err := h.policies.ReadPolicy(ctx, tenant.ID(string(tenantID)))
	if err != nil {
		return 0, fmt.Errorf("orders home: policy: %w", err)
	}
	return v.Policy.Expiry.BusinessDayUTCOffsetMinutes, nil
}

// StateCounts satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) StateCounts(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, from, to time.Time) ([]homefacts.StateCount, error) {
	tid, leads, err := homeArgs(tenantID, r)
	if err != nil {
		return nil, err
	}
	var out []homefacts.StateCount
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := h.q.WithTx(tx).HomeOrderStateCounts(ctx, db.HomeOrderStateCountsParams{
			TenantID: tid, PlacedFrom: pgconv.PgRequiredTimestamp(from), PlacedTo: pgconv.PgRequiredTimestamp(to),
			RestrictLeads: r.Restricted, LeadIds: leads,
		})
		if qerr != nil {
			return fmt.Errorf("orders home: state counts: %w", qerr)
		}
		out = make([]homefacts.StateCount, 0, len(rows))
		for _, row := range rows {
			out = append(out, homefacts.StateCount{State: row.State, Count: row.Orders})
		}
		return nil
	})
	return out, err
}

// PackedWaitingForInvoice satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) PackedWaitingForInvoice(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, cutoff time.Time, limit int) (homefacts.WaitingOrders, error) {
	tid, leads, err := homeArgs(tenantID, r)
	if err != nil {
		return homefacts.WaitingOrders{}, err
	}
	var out homefacts.WaitingOrders
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := h.q.WithTx(tx).HomePackedWaiting(ctx, db.HomePackedWaitingParams{
			Cutoff: pgconv.PgRequiredTimestamp(cutoff), TenantID: tid, RestrictLeads: r.Restricted, LeadIds: leads,
			//nolint:gosec // limit is a small constant chosen by the Home (at most a handful of rows)
			RowLimit: int32(limit),
		})
		if qerr != nil {
			return fmt.Errorf("orders home: packed waiting: %w", qerr)
		}
		out.Oldest = make([]homefacts.OrderRow, 0, len(rows))
		for _, row := range rows {
			out.Total, out.OverCutoff = row.Total, row.OverCutoff // the same on every row
			out.Oldest = append(out.Oldest, homefacts.OrderRow{
				ID: uuid.UUID(row.ID.Bytes).String(), CustomerLeadID: uuid.UUID(row.CustomerLeadID.Bytes).String(),
				State: row.State, TotalPaise: row.GrandTotalPaise, Items: row.ItemCount, At: row.At.Time,
			})
		}
		return nil
	})
	return out, err
}

// Recent satisfies [homefacts.OrdersFacts].
func (h *HomeFacts) Recent(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, limit int) ([]homefacts.OrderRow, error) {
	tid, leads, err := homeArgs(tenantID, r)
	if err != nil {
		return nil, err
	}
	var out []homefacts.OrderRow
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := h.q.WithTx(tx).HomeRecentOrders(ctx, db.HomeRecentOrdersParams{
			TenantID: tid, RestrictLeads: r.Restricted, LeadIds: leads,
			//nolint:gosec // limit is a small constant chosen by the Home (at most a handful of rows)
			RowLimit: int32(limit),
		})
		if qerr != nil {
			return fmt.Errorf("orders home: recent: %w", qerr)
		}
		out = make([]homefacts.OrderRow, 0, len(rows))
		for _, row := range rows {
			out = append(out, homefacts.OrderRow{
				ID: uuid.UUID(row.ID.Bytes).String(), CustomerLeadID: uuid.UUID(row.CustomerLeadID.Bytes).String(),
				State: row.State, TotalPaise: row.GrandTotalPaise, Items: row.ItemCount, At: row.CreatedAt.Time,
			})
		}
		return nil
	})
	return out, err
}

// homeArgs parses the tenant and the restriction's lead ids. The array is never nil: a
// nil array binds as NULL, and `= ANY(NULL)` would match nothing by accident, not by rule.
func homeArgs(tenantID tenancy.ID, r homefacts.LeadRestriction) (pgtype.UUID, []pgtype.UUID, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return pgtype.UUID{}, nil, fmt.Errorf("orders home: parse tenant id: %w", err)
	}
	leads, err := listLeadIDs(r.LeadIDs)
	if err != nil {
		return pgtype.UUID{}, nil, err
	}
	return pgconv.PgUUID(tid), leads, nil
}
