package adapters

import (
	"context"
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
	p := db.InsertMemberHandoverParams{
		Reason: h.Reason, WorkTo: string(h.WorkTo),
		ReportsMoved: int32(h.ReportsMoved), ReportsSkipped: int32(h.ReportsSkipped), //nolint:gosec // bounded by a company's size
		RequestsCancelled: int32(h.RequestsCancelled), //nolint:gosec // bounded by a member's open requests
		CreatedAt:         pgconv.PgRequiredTimestamp(h.At),
	}
	var err error
	for _, f := range []struct {
		raw string
		dst *pgtype.UUID
		req bool
	}{
		{h.ID, &p.ID, true}, {h.TenantID.String(), &p.TenantID, true}, {h.MembershipID.String(), &p.MembershipID, true},
		{h.RequestedBy.String(), &p.RequestedByMembershipID, false},
		{h.WorkTarget.String(), &p.WorkTargetMembershipID, false},
		{h.ReportsTo.String(), &p.ReportsToMembershipID, false},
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
func (s *MemberHandoverPG) InsertResult(ctx context.Context, r command.HandoverResult) error {
	p := db.InsertMemberHandoverResultParams{
		Kind: r.Kind, Chosen: r.Chosen,
		Assigned: int32(r.Assigned), Remaining: int32(r.Remaining), //nolint:gosec // bounded by one member's records
		CreatedAt: pgconv.PgRequiredTimestamp(r.At),
	}
	var err error
	if p.HandoverID, err = reqUUID(r.HandoverID); err != nil {
		return err
	}
	if p.TenantID, err = reqUUID(r.TenantID.String()); err != nil {
		return err
	}
	if p.TargetMembershipID, err = optUUID(r.Target.String()); err != nil {
		return err
	}
	if err := s.run(ctx, r.TenantID, func(q *db.Queries) error { return q.InsertMemberHandoverResult(ctx, p) }); err != nil {
		return fmt.Errorf("member handover: insert result: %w", err)
	}
	return nil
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
		v := &query.HandoverView{
			ID: pgconv.UUIDFromPg(row.ID).String(), WorkTo: membership.HandoverTo(row.WorkTo),
			WorkTarget:        idOrZero[membership.ID](row.WorkTargetMembershipID),
			ReportsTo:         idOrZero[membership.ID](row.ReportsToMembershipID),
			ReportsMoved:      int(row.ReportsMoved),
			ReportsSkipped:    int(row.ReportsSkipped),
			RequestsCancelled: int(row.RequestsCancelled),
		}
		for _, r := range res {
			v.Results = append(v.Results, query.HandoverResultView{
				Kind: r.Kind, Target: idOrZero[membership.ID](r.TargetMembershipID), Chosen: r.Chosen,
				Assigned: int(r.Assigned), Remaining: int(r.Remaining),
			})
		}
		out = v
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("member handover: latest: %w", err)
	}
	return out, nil
}
