package adapters

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// MemberHandoverPG is the pgx/sqlc store of leaver handovers (ADR 0077). Every statement joins the
// caller's transaction when there is one, so the plan commits with the deactivation it came from.
type MemberHandoverPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewMemberHandoverPG wires the store.
func NewMemberHandoverPG(pool *pgxpool.Pool, tx *pg.Transactor) *MemberHandoverPG {
	if pool == nil || tx == nil {
		panic("adapters: NewMemberHandoverPG pool and transactor required")
	}
	return &MemberHandoverPG{tx: tx, q: db.New(pool)}
}

var (
	_ command.HandoverStore = (*MemberHandoverPG)(nil)
	_ query.HandoverReader  = (*MemberHandoverPG)(nil)
)

func (s *MemberHandoverPG) run(ctx context.Context, tenantID tenant.ID, fn func(q *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(s.q.WithTx(tx))
	}
	return s.tx.WithinTxPgx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, func(ctx context.Context, tx pgx.Tx) error {
		return fn(s.q.WithTx(tx))
	})
}

func optUUID(raw string) (pgtype.UUID, error) {
	if raw == "" {
		return pgtype.UUID{}, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("handover: parse id %q: %w", raw, err)
	}
	return pgconv.PgUUID(id), nil
}

func reqUUID(raw string) (pgtype.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("handover: parse id %q: %w", raw, err)
	}
	return pgconv.PgUUID(id), nil
}

// Insert satisfies [command.HandoverStore].
func (s *MemberHandoverPG) Insert(ctx context.Context, h command.HandoverRecord) error {
	plan, err := json.Marshal(integrationevents.HandoverPlanOf(h.Plan))
	if err != nil {
		return fmt.Errorf("member handover: encode plan: %w", err)
	}
	if h.Plan.IsZero() {
		plan = []byte("{}")
	}
	p := db.InsertMemberHandoverParams{
		Plan:   plan,
		Reason: h.Reason, WorkTo: string(h.WorkTo),
		ReportsMoved: int32(h.ReportsMoved), ReportsSkipped: int32(h.ReportsSkipped), //nolint:gosec // bounded by a company's size
		RequestsCancelled:    int32(h.RequestsCancelled),    //nolint:gosec // bounded by a member's open requests
		RequestsWaiting:      int32(h.RequestsWaiting),      //nolint:gosec // bounded by a company's open requests
		RequestsWaitingMoved: int32(h.RequestsWaitingMoved), //nolint:gosec // at most RequestsWaiting
		CreatedAt:            pgconv.PgRequiredTimestamp(h.At),
		MovedReportIds:       make([]pgtype.UUID, 0, len(h.MovedReports)),
	}
	for _, id := range h.MovedReports {
		moved, err := reqUUID(id.String())
		if err != nil {
			return err
		}
		p.MovedReportIds = append(p.MovedReportIds, moved)
	}
	for _, f := range []struct {
		raw string
		dst *pgtype.UUID
		req bool
	}{
		{h.ID, &p.ID, true}, {h.TenantID.String(), &p.TenantID, true}, {h.MembershipID.String(), &p.MembershipID, true},
		{h.RequestedBy.String(), &p.CreatedByMembershipID, false},
		{h.WorkTarget.String(), &p.WorkTargetMembershipID, false},
		{h.ReportsTo.String(), &p.ReportsToMembershipID, false},
		{h.Lead.String(), &p.LeadMembershipID, false},
		{h.OperatorPersonID.String(), &p.ActOperatorID, false},
	} {
		if f.req {
			*f.dst, err = reqUUID(f.raw)
		} else {
			*f.dst, err = optUUID(f.raw)
		}
		if err != nil {
			return err
		}
	}
	if err := s.run(ctx, h.TenantID, func(q *db.Queries) error { return q.InsertMemberHandover(ctx, p) }); err != nil {
		return fmt.Errorf("member handover: insert: %w", err)
	}
	return nil
}

// InsertResult satisfies [command.HandoverStore].
func (s *MemberHandoverPG) InsertResult(ctx context.Context, r command.HandoverResult) (bool, error) {
	p := db.InsertMemberHandoverResultParams{
		Kind: r.Kind, Chosen: r.Chosen,
		Assigned: int32(r.Assigned), Remaining: int32(r.Remaining), //nolint:gosec // bounded by one member's records
		CreatedAt: pgconv.PgRequiredTimestamp(r.At),
	}
	var err error
	if p.HandoverID, err = reqUUID(r.HandoverID); err != nil {
		return false, err
	}
	if p.TenantID, err = reqUUID(r.TenantID.String()); err != nil {
		return false, err
	}
	if p.TargetMembershipID, err = optUUID(r.Target.String()); err != nil {
		return false, err
	}
	var rows int64
	if err := s.run(ctx, r.TenantID, func(q *db.Queries) (qerr error) {
		// one result of a handover at a time, until the caller's transaction ends (LVR-I3): the caller
		// that stores the last kind reads every kind stored before it
		if qerr = q.LockMemberHandover(ctx, p.HandoverID); qerr != nil {
			return qerr
		}
		rows, qerr = q.InsertMemberHandoverResult(ctx, p)
		return qerr
	}); err != nil {
		return false, fmt.Errorf("member handover: insert result: %w", err)
	}
	return rows == 1, nil
}

// handoverRow is the columns both latest-handover reads answer (sqlc gives each its own row type).
type handoverRow struct {
	id, createdBy, lead, target, reportsTo           pgtype.UUID
	workTo                                           string
	reportsMoved, reportsSkipped, cancelled, waiting int32
	waitingMoved                                     int32
	movedReports                                     []pgtype.UUID
	createdAt, lastRetryAt                           pgtype.Timestamptz
	plan                                             []byte
}

func handoverViewOf(row handoverRow) *query.HandoverView {
	v := &query.HandoverView{
		ID: pgconv.UUIDFromPg(row.id).String(), WorkTo: membership.HandoverTo(row.workTo),
		RequestedBy:       idOrZero[membership.ID](row.createdBy),
		Lead:              idOrZero[membership.ID](row.lead),
		WorkTarget:        idOrZero[membership.ID](row.target),
		ReportsTo:         idOrZero[membership.ID](row.reportsTo),
		ReportsMoved:      int(row.reportsMoved),
		ReportsSkipped:    int(row.reportsSkipped),
		RequestsCancelled: int(row.cancelled),
		RequestsWaiting:   int(row.waiting),
		RequestsMoved:     int(row.waitingMoved),
		CreatedAt:         pgconv.TimeFromPg(row.createdAt),
		LastRetryAt:       pgconv.TimeFromPg(row.lastRetryAt),
		Plan:              row.plan,
	}
	for _, id := range row.movedReports {
		v.MovedReports = append(v.MovedReports, idOrZero[membership.ID](id))
	}
	return v
}

// LatestForRetry satisfies [command.HandoverRetryReader]: the member's latest hand-over as a retry
// needs it, from the same two reads as [MemberHandoverPG.Latest].
func (s *MemberHandoverPG) LatestForRetry(ctx context.Context, tenantID tenant.ID, id membership.ID) (*command.HandoverToRetry, error) {
	v, err := s.Latest(ctx, tenantID, id)
	if err != nil || v == nil {
		return nil, err
	}
	since := v.CreatedAt
	if v.LastRetryAt.After(since) {
		since = v.LastRetryAt
	}
	return &command.HandoverToRetry{ID: v.ID, Plan: v.Plan, Missing: v.MissingKinds(), Since: since}, nil
}

var _ command.HandoverRetryReader = (*MemberHandoverPG)(nil)

// InsertRetry satisfies [command.HandoverStore].
func (s *MemberHandoverPG) InsertRetry(ctx context.Context, r command.HandoverRetry) error {
	p := db.InsertMemberHandoverRetryParams{CreatedAt: pgconv.PgRequiredTimestamp(r.At)}
	var err error
	for _, f := range []struct {
		raw string
		dst *pgtype.UUID
		req bool
	}{
		{r.ID, &p.ID, true}, {r.HandoverID, &p.HandoverID, true}, {r.TenantID.String(), &p.TenantID, true},
		{r.RequestedBy.String(), &p.CreatedByMembershipID, false}, {r.OperatorPersonID.String(), &p.ActOperatorID, false},
	} {
		if f.req {
			*f.dst, err = reqUUID(f.raw)
		} else {
			*f.dst, err = optUUID(f.raw)
		}
		if err != nil {
			return err
		}
	}
	if err := s.run(ctx, r.TenantID, func(q *db.Queries) error {
		if qerr := q.LockMemberHandover(ctx, p.HandoverID); qerr != nil {
			return qerr
		}
		return q.InsertMemberHandoverRetry(ctx, p)
	}); err != nil {
		return fmt.Errorf("member handover: insert retry: %w", err)
	}
	return nil
}

func handoverResultView(kind string, target pgtype.UUID, chosen string, assigned, remaining int32) query.HandoverResultView {
	return query.HandoverResultView{
		Kind: kind, Target: idOrZero[membership.ID](target), Chosen: chosen, Assigned: int(assigned), Remaining: int(remaining),
	}
}

// LatestOf satisfies [query.HandoverReader]: the newest handover of each of the members that has one,
// in two reads whatever the number of members (the handovers, then all their results).
func (s *MemberHandoverPG) LatestOf(ctx context.Context, tenantID tenant.ID, ids []membership.ID) (map[membership.ID]*query.HandoverView, error) {
	out := make(map[membership.ID]*query.HandoverView, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	tid, err := reqUUID(tenantID.String())
	if err != nil {
		return nil, err
	}
	members := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		m, perr := reqUUID(id.String())
		if perr != nil {
			return nil, perr
		}
		members = append(members, m)
	}
	err = s.run(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.ListLatestMemberHandovers(ctx, db.ListLatestMemberHandoversParams{TenantID: tid, MembershipIds: members})
		if qerr != nil || len(rows) == 0 {
			return qerr
		}
		handovers := make([]pgtype.UUID, 0, len(rows))
		byHandover := make(map[string]*query.HandoverView, len(rows))
		for _, row := range rows {
			v := handoverViewOf(handoverRow{
				id: row.ID, createdBy: row.CreatedByMembershipID, lead: row.LeadMembershipID, target: row.WorkTargetMembershipID,
				reportsTo: row.ReportsToMembershipID, workTo: row.WorkTo, reportsMoved: row.ReportsMoved, reportsSkipped: row.ReportsSkipped,
				cancelled: row.RequestsCancelled, waiting: row.RequestsWaiting, waitingMoved: row.RequestsWaitingMoved, movedReports: row.MovedReportIds,
				createdAt: row.CreatedAt, lastRetryAt: row.LastRetryAt, plan: row.Plan,
			})
			out[membership.ID(pgconv.UUIDFromPg(row.MembershipID).String())] = v
			byHandover[v.ID] = v
			handovers = append(handovers, row.ID)
		}
		res, qerr := q.ListMemberHandoverResultsOf(ctx, db.ListMemberHandoverResultsOfParams{TenantID: tid, HandoverIds: handovers})
		if qerr != nil {
			return qerr
		}
		for _, r := range res {
			if v := byHandover[pgconv.UUIDFromPg(r.HandoverID).String()]; v != nil {
				v.Results = append(v.Results, handoverResultView(r.Kind, r.TargetMembershipID, r.Chosen, r.Assigned, r.Remaining))
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("member handover: latest of members: %w", err)
	}
	return out, nil
}

// Latest satisfies [command.HandoverReader]: the member's newest handover with its results, or
// (nil, nil) when the member never had one.
func (s *MemberHandoverPG) Latest(ctx context.Context, tenantID tenant.ID, id membership.ID) (*query.HandoverView, error) {
	tid, err := reqUUID(tenantID.String())
	if err != nil {
		return nil, err
	}
	mid, err := reqUUID(id.String())
	if err != nil {
		return nil, err
	}
	var out *query.HandoverView
	err = s.run(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.GetLatestMemberHandover(ctx, db.GetLatestMemberHandoverParams{TenantID: tid, MembershipID: mid})
		if qerr != nil || len(rows) == 0 {
			return qerr
		}
		row := rows[0]
		res, qerr := q.ListMemberHandoverResults(ctx, db.ListMemberHandoverResultsParams{TenantID: tid, HandoverID: row.ID})
		if qerr != nil {
			return qerr
		}
		v := handoverViewOf(handoverRow{
			id: row.ID, createdBy: row.CreatedByMembershipID, lead: row.LeadMembershipID, target: row.WorkTargetMembershipID,
			reportsTo: row.ReportsToMembershipID, workTo: row.WorkTo, reportsMoved: row.ReportsMoved, reportsSkipped: row.ReportsSkipped,
			cancelled: row.RequestsCancelled, waiting: row.RequestsWaiting, waitingMoved: row.RequestsWaitingMoved, movedReports: row.MovedReportIds,
			createdAt: row.CreatedAt, lastRetryAt: row.LastRetryAt, plan: row.Plan,
		})
		for _, r := range res {
			v.Results = append(v.Results, handoverResultView(r.Kind, r.TargetMembershipID, r.Chosen, r.Assigned, r.Remaining))
		}
		out = v
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("member handover: latest: %w", err)
	}
	return out, nil
}
