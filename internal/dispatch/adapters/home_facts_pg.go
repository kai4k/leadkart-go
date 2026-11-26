// home_facts_pg.go — the Dispatch side of the Home summary (web contract A-1): what this
// module states about its own consignment notes, as [homefacts.DispatchReader]. Three
// bounded statements over the open notes, in one tenant transaction (RLS binds as well as
// the tenant_id predicate).

package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
)

// HomeFacts is the pgx/sqlc-backed [homefacts.DispatchReader].
type HomeFacts struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ homefacts.DispatchReader = (*HomeFacts)(nil)

// NewHomeFacts wires the reader.
func NewHomeFacts(pool *pgxpool.Pool, tx *pg.Transactor) *HomeFacts {
	return &HomeFacts{tx: tx, q: db.New(pool)}
}

// State satisfies [homefacts.DispatchReader].
func (h *HomeFacts) State(ctx context.Context, tenantID tenancy.ID, now, sendCutoff time.Time, roadRows, waitingRows int) (homefacts.DispatchState, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return homefacts.DispatchState{}, fmt.Errorf("dispatch home: parse tenant id: %w", err)
	}
	var out homefacts.DispatchState
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := h.q.WithTx(tx)
		c, cerr := q.HomeDispatchCounts(ctx, db.HomeDispatchCountsParams{
			TenantID: pgconv.PgUUID(tid), Now: pgconv.PgRequiredTimestamp(now), SendCutoff: pgconv.PgRequiredTimestamp(sendCutoff),
		})
		if cerr != nil {
			return fmt.Errorf("dispatch home: counts: %w", cerr)
		}
		out = homefacts.DispatchState{ToSend: c.ToSend, ToSendOver: c.ToSendOver, OnRoad: c.OnRoad, Late: c.Late}
		if roadRows > 0 && c.OnRoad > 0 {
			//nolint:gosec // the row limits are small constants chosen by the Home
			rows, rerr := q.HomeRoadRows(ctx, db.HomeRoadRowsParams{TenantID: pgconv.PgUUID(tid), RowLimit: int32(roadRows)})
			if rerr != nil {
				return fmt.Errorf("dispatch home: road: %w", rerr)
			}
			for _, row := range rows {
				out.Road = append(out.Road, consignment(row))
			}
		}
		if waitingRows > 0 && c.ToSend > 0 {
			//nolint:gosec // the row limits are small constants chosen by the Home
			rows, rerr := q.HomeWaitingRows(ctx, db.HomeWaitingRowsParams{TenantID: pgconv.PgUUID(tid), RowLimit: int32(waitingRows)})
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

func consignment(r db.HomeRoadRowsRow) homefacts.Consignment {
	return homefacts.Consignment{
		ID: uuid.UUID(r.ID.Bytes).String(), OrderID: uuid.UUID(r.OrderID.Bytes).String(),
		Carrier: r.CarrierName, Docket: r.DocketNumber, Boxes: int64(r.BoxCount),
		ExpectedAt: pgconv.TimeFromPg(r.ExpectedDeliveryAt), DispatchedAt: pgconv.TimeFromPg(r.DispatchedAt), CreatedAt: pgconv.TimeFromPg(r.CreatedAt),
	}
}
