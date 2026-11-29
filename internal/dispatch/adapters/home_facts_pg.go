// home_facts_pg.go — the Dispatch side of the Home summary (web contract A-1): what this
// module states about its own consignment notes, as [homefacts.DispatchReader]. Three
// bounded statements over the open notes, in one tenant transaction (RLS binds as well as
// the tenant_id predicate), inside the caller's lead scope (a note follows its order's, and
// carries that order's customer lead).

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
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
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

// State satisfies [homefacts.DispatchReader]. A restricted scope reads the notes of its leads
// only, by the note's own customer_lead_id (review RG1-C2 on RG2-I2, the binding of the
// dispatch list C-3); a scope that holds no lead has no note and reads nothing.
func (h *HomeFacts) State(ctx context.Context, tenantID tenancy.ID, r homefacts.LeadRestriction, now, sendCutoff time.Time, roadRows, waitingRows int) (homefacts.DispatchState, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return homefacts.DispatchState{}, fmt.Errorf("dispatch home: parse tenant id: %w", err)
	}
	leads := query.LeadFilter{Restricted: r.Restricted, IDs: r.LeadIDs}
	if leads.SeesNothing() {
		return homefacts.DispatchState{}, nil
	}
	leadIDs, err := leadIDsParam(leads)
	if err != nil {
		return homefacts.DispatchState{}, fmt.Errorf("dispatch home: %w", err)
	}
	read := homeReads{tenant: pgconv.PgUUID(tid), restricted: r.Restricted, leadIDs: leadIDs}
	var out homefacts.DispatchState
	err = h.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := h.q.WithTx(tx)
		c, cerr := read.counts(ctx, q, now, sendCutoff)
		if cerr != nil {
			return fmt.Errorf("dispatch home: counts: %w", cerr)
		}
		out = c
		if roadRows > 0 && c.OnRoad > 0 {
			if out.Road, cerr = read.road(ctx, q, roadRows); cerr != nil {
				return fmt.Errorf("dispatch home: road: %w", cerr)
			}
		}
		if waitingRows > 0 && c.ToSend > 0 {
			if out.Waiting, cerr = read.waiting(ctx, q, waitingRows); cerr != nil {
				return fmt.Errorf("dispatch home: waiting: %w", cerr)
			}
		}
		return nil
	})
	return out, err
}

// homeReads picks, per read, the whole-company statement or its lead-scoped twin (two
// statements, never a catch-all, so a generic plan keeps the lead index).
type homeReads struct {
	tenant     pgtype.UUID
	restricted bool
	leadIDs    []pgtype.UUID
}

func (r homeReads) counts(ctx context.Context, q *db.Queries, now, sendCutoff time.Time) (homefacts.DispatchState, error) {
	at, cutoff := pgconv.PgRequiredTimestamp(now), pgconv.PgRequiredTimestamp(sendCutoff)
	if r.restricted {
		c, err := q.HomeDispatchCountsOfLeads(ctx, db.HomeDispatchCountsOfLeadsParams{TenantID: r.tenant, LeadIds: r.leadIDs, Now: at, SendCutoff: cutoff})
		return homefacts.DispatchState{ToSend: c.ToSend, ToSendOver: c.ToSendOver, OnRoad: c.OnRoad, Late: c.Late}, err
	}
	c, err := q.HomeDispatchCounts(ctx, db.HomeDispatchCountsParams{TenantID: r.tenant, Now: at, SendCutoff: cutoff})
	return homefacts.DispatchState{ToSend: c.ToSend, ToSendOver: c.ToSendOver, OnRoad: c.OnRoad, Late: c.Late}, err
}

func (r homeReads) road(ctx context.Context, q *db.Queries, limit int) ([]homefacts.Consignment, error) {
	lim := int32(limit) //nolint:gosec // the row limits are small constants chosen by the Home
	if r.restricted {
		rows, err := q.HomeRoadRowsOfLeads(ctx, db.HomeRoadRowsOfLeadsParams{TenantID: r.tenant, LeadIds: r.leadIDs, RowLimit: lim})
		return consignments(rows, func(row db.HomeRoadRowsOfLeadsRow) db.HomeRoadRowsRow { return db.HomeRoadRowsRow(row) }), err
	}
	rows, err := q.HomeRoadRows(ctx, db.HomeRoadRowsParams{TenantID: r.tenant, RowLimit: lim})
	return consignments(rows, func(row db.HomeRoadRowsRow) db.HomeRoadRowsRow { return row }), err
}

func (r homeReads) waiting(ctx context.Context, q *db.Queries, limit int) ([]homefacts.Consignment, error) {
	lim := int32(limit) //nolint:gosec // the row limits are small constants chosen by the Home
	if r.restricted {
		rows, err := q.HomeWaitingRowsOfLeads(ctx, db.HomeWaitingRowsOfLeadsParams{TenantID: r.tenant, LeadIds: r.leadIDs, RowLimit: lim})
		return consignments(rows, func(row db.HomeWaitingRowsOfLeadsRow) db.HomeRoadRowsRow { return db.HomeRoadRowsRow(row) }), err
	}
	rows, err := q.HomeWaitingRows(ctx, db.HomeWaitingRowsParams{TenantID: r.tenant, RowLimit: lim})
	return consignments(rows, func(row db.HomeWaitingRowsRow) db.HomeRoadRowsRow { return db.HomeRoadRowsRow(row) }), err
}

// consignments maps the rows of any of the four row statements (one column list) to the Home's
// rows; nil for none.
func consignments[R any](rows []R, as func(R) db.HomeRoadRowsRow) []homefacts.Consignment {
	var out []homefacts.Consignment
	for _, row := range rows {
		out = append(out, consignment(as(row)))
	}
	return out
}

func consignment(r db.HomeRoadRowsRow) homefacts.Consignment {
	return homefacts.Consignment{
		ID: uuid.UUID(r.ID.Bytes).String(), OrderID: uuid.UUID(r.OrderID.Bytes).String(),
		CustomerLeadID: uuid.UUID(r.CustomerLeadID.Bytes).String(),
		Carrier:        r.CarrierName, Docket: r.DocketNumber, Boxes: int64(r.BoxCount),
		ExpectedAt: pgconv.TimeFromPg(r.ExpectedDeliveryAt), DispatchedAt: pgconv.TimeFromPg(r.DispatchedAt), CreatedAt: pgconv.TimeFromPg(r.CreatedAt),
	}
}
