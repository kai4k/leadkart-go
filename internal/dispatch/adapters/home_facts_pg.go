// home_facts_pg.go — the Dispatch side of the Home summary (web contract A-1): what this
// module states about its own consignment notes, as [homefacts.DispatchReader]. Three
// bounded statements over the open notes, in one tenant transaction (RLS binds as well as
// the tenant_id predicate), inside the caller's lead scope (a note follows its order's).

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
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
)

// HomeFacts is the pgx/sqlc-backed [homefacts.DispatchReader].
type HomeFacts struct {
	tx     *pg.Transactor
	q      *db.Queries
	orders homefacts.OrderLister
}

var _ homefacts.DispatchReader = (*HomeFacts)(nil)

// NewHomeFacts wires the reader. orders answers which orders a restricted scope's leads
// hold (Orders' data, bound by the composition root): a note follows its order's scope.
func NewHomeFacts(pool *pgxpool.Pool, tx *pg.Transactor, orders homefacts.OrderLister) *HomeFacts {
	if orders == nil {
		panic("dispatch adapters: NewHomeFacts needs the orders-of-leads reader")
	}
	return &HomeFacts{tx: tx, q: db.New(pool), orders: orders}
}

// State satisfies [homefacts.DispatchReader]. A restricted scope reads the notes of its
// leads' orders only (review RG1-C2, the binding of the dispatch list, C-3); a scope that
// holds no lead, or whose leads hold no order, has no note and reads nothing.
func (h *HomeFacts) State(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, now, sendCutoff time.Time, roadRows, waitingRows int) (homefacts.DispatchState, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return homefacts.DispatchState{}, fmt.Errorf("dispatch home: parse tenant id: %w", err)
	}
	orderIDs := []pgtype.UUID{} // never nil: a nil array binds as NULL
	if r.Restricted {
		if orderIDs, err = h.ordersOf(ctx, tenantID, r.LeadIDs); err != nil || len(orderIDs) == 0 {
			return homefacts.DispatchState{}, err
		}
	}
	tenant := pgconv.PgUUID(tid)
	var out homefacts.DispatchState
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := h.q.WithTx(tx)
		c, cerr := q.HomeDispatchCounts(ctx, db.HomeDispatchCountsParams{
			TenantID: tenant, Now: pgconv.PgRequiredTimestamp(now), SendCutoff: pgconv.PgRequiredTimestamp(sendCutoff),
			RestrictOrders: r.Restricted, OrderIds: orderIDs,
		})
		if cerr != nil {
			return fmt.Errorf("dispatch home: counts: %w", cerr)
		}
		out = homefacts.DispatchState{ToSend: c.ToSend, ToSendOver: c.ToSendOver, OnRoad: c.OnRoad, Late: c.Late}
		if roadRows > 0 && c.OnRoad > 0 {
			rows, rerr := q.HomeRoadRows(ctx, db.HomeRoadRowsParams{
				//nolint:gosec // the row limits are small constants chosen by the Home
				TenantID: tenant, RestrictOrders: r.Restricted, OrderIds: orderIDs, RowLimit: int32(roadRows),
			})
			if rerr != nil {
				return fmt.Errorf("dispatch home: road: %w", rerr)
			}
			for _, row := range rows {
				out.Road = append(out.Road, consignment(row))
			}
		}
		if waitingRows > 0 && c.ToSend > 0 {
			rows, rerr := q.HomeWaitingRows(ctx, db.HomeWaitingRowsParams{
				//nolint:gosec // the row limits are small constants chosen by the Home
				TenantID: tenant, RestrictOrders: r.Restricted, OrderIds: orderIDs, RowLimit: int32(waitingRows),
			})
			if rerr != nil {
				return fmt.Errorf("dispatch home: waiting: %w", rerr)
			}
			for _, row := range rows {
				out.Waiting = append(out.Waiting, consignment(db.HomeRoadRowsRow(row)))
			}
		}
		return nil
	})
	return out, err
}

// ordersOf resolves the orders of a restricted scope's leads (none for no lead).
func (h *HomeFacts) ordersOf(ctx context.Context, tenantID tenancy.ID, leadIDs []string) ([]pgtype.UUID, error) {
	if len(leadIDs) == 0 {
		return nil, nil
	}
	ids, err := h.orders.OrderIDsOfLeads(ctx, tenantID, leadIDs)
	if err != nil {
		return nil, fmt.Errorf("dispatch home: orders of the scope: %w", err)
	}
	out := make([]pgtype.UUID, 0, len(ids))
	for _, s := range ids {
		u, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("dispatch home: parse order id %q: %w", s, perr)
		}
		out = append(out, pgconv.PgUUID(u))
	}
	return out, nil
}

func consignment(r db.HomeRoadRowsRow) homefacts.Consignment {
	return homefacts.Consignment{
		ID: uuid.UUID(r.ID.Bytes).String(), OrderID: uuid.UUID(r.OrderID.Bytes).String(),
		Carrier: r.CarrierName, Docket: r.DocketNumber, Boxes: int64(r.BoxCount),
		ExpectedAt: pgconv.TimeFromPg(r.ExpectedDeliveryAt), DispatchedAt: pgconv.TimeFromPg(r.DispatchedAt), CreatedAt: pgconv.TimeFromPg(r.CreatedAt),
	}
}
