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
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// TargetReader is the pgx/sqlc-backed [query.TargetReader]. One tenant transaction per read,
// every statement bounded by the months asked and the members in scope.
type TargetReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ query.TargetReader = (*TargetReader)(nil)

// NewTargetReader wires the reader.
func NewTargetReader(pool *pgxpool.Pool, tx *pg.Transactor) *TargetReader {
	return &TargetReader{tx: tx, q: db.New(pool)}
}

func (r *TargetReader) run(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error) error {
	t, err := uuid.Parse(string(tenantID))
	if err != nil {
		return fmt.Errorf("orders targets: parse tenant id: %w", err)
	}
	return r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, r.q.WithTx(tx), pgconv.PgUUID(t))
	})
}

// Board satisfies [query.TargetReader].
func (r *TargetReader) Board(ctx context.Context, tenantID tenancy.ID, req query.BoardRequest) (query.BoardData, error) {
	members, err := pgconv.ParseUUIDs("orders targets: member id", req.Members)
	if err != nil {
		return query.BoardData{}, err
	}
	out := query.BoardData{}
	err = r.run(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		products, err := loadPlans(ctx, q, tid, req, members, &out)
		if err != nil {
			return err
		}
		from, to := pgconv.PgRequiredTimestamp(req.From), pgconv.PgRequiredTimestamp(req.To)
		if out.Achieved, err = achievedByMember(ctx, q, tid, req.Basis, !req.All, members, from, to); err != nil {
			return err
		}
		if len(products) == 0 || len(members) == 0 && !req.All {
			return nil
		}
		// the boxes are read for the members that have plans only; for the whole company the
		// members are the ones the plans name
		return loadBoxes(ctx, q, tid, req.Basis, plannedMembers(out.Plans), products, from, to, &out)
	})
	return out, err
}

// loadPlans reads the plans and their lines into out and returns the products the lines name.
func loadPlans(ctx context.Context, q *db.Queries, tid pgtype.UUID, req query.BoardRequest, members []pgtype.UUID, out *query.BoardData) ([]pgtype.UUID, error) {
	plans, err := q.ListTargetPlans(ctx, db.ListTargetPlansParams{
		TenantID: tid, PeriodFrom: req.PeriodFrom, PeriodTo: req.PeriodTo, RestrictMembers: !req.All, MemberIds: members,
	})
	if err != nil {
		return nil, fmt.Errorf("orders targets: plans: %w", err)
	}
	for _, p := range plans {
		row := query.PlanRow{
			MembershipID: id(p.MembershipID), Period: p.Period, ValuePaise: p.ValuePaise, Version: int(p.Version),
			UpdatedAt: pgconv.TimeFromPg(p.UpdatedAt),
		}
		if p.UpdatedBy.Valid {
			row.UpdatedBy = id(p.UpdatedBy)
		}
		out.Plans = append(out.Plans, row)
	}
	lines, err := q.ListTargetPlanLines(ctx, db.ListTargetPlanLinesParams{
		TenantID: tid, PeriodFrom: req.PeriodFrom, PeriodTo: req.PeriodTo, RestrictMembers: !req.All, MemberIds: members,
	})
	if err != nil {
		return nil, fmt.Errorf("orders targets: lines: %w", err)
	}
	var products []pgtype.UUID
	seen := map[pgtype.UUID]struct{}{}
	for _, l := range lines {
		out.Lines = append(out.Lines, query.PlanLineRow{
			MembershipID: id(l.MembershipID), Period: l.Period, ProductID: id(l.ProductID), Quantity: l.Quantity,
		})
		if _, dup := seen[l.ProductID]; !dup {
			seen[l.ProductID] = struct{}{}
			products = append(products, l.ProductID)
		}
	}
	return products, nil
}

// achievedByMember is what each member sold in [from, to) on a sales basis: the one read of
// "achieved" the board and the Home share. restrict false is the whole company.
func achievedByMember(ctx context.Context, q *db.Queries, tid pgtype.UUID, basis string, restrict bool, members []pgtype.UUID, from, to pgtype.Timestamptz) (map[string]int64, error) {
	out := map[string]int64{}
	if !billed(basis) {
		rows, err := q.BookedByMember(ctx, db.BookedByMemberParams{TenantID: tid, FromAt: from, ToAt: to, RestrictMembers: restrict, MemberIds: members})
		if err != nil {
			return nil, fmt.Errorf("orders targets: booked: %w", err)
		}
		for _, row := range rows {
			out[id(row.SellerMembershipID)] = row.Paise
		}
		return out, nil
	}
	rows, err := q.BilledByMember(ctx, db.BilledByMemberParams{TenantID: tid, FromAt: from, ToAt: to, RestrictMembers: restrict, MemberIds: members})
	if err != nil {
		return nil, fmt.Errorf("orders targets: billed: %w", err)
	}
	for _, row := range rows {
		out[id(row.SellerMembershipID)] = row.Paise
	}
	return out, nil
}

// loadBoxes reads the boxes the planned members sold of the products their plans name.
func loadBoxes(ctx context.Context, q *db.Queries, tid pgtype.UUID, basis string, planned, products []pgtype.UUID, from, to pgtype.Timestamptz, out *query.BoardData) error {
	if !billed(basis) {
		rows, err := q.BookedProductsByMember(ctx, db.BookedProductsByMemberParams{TenantID: tid, FromAt: from, ToAt: to, MemberIds: planned, ProductIds: products})
		if err != nil {
			return fmt.Errorf("orders targets: booked boxes: %w", err)
		}
		for _, row := range rows {
			out.Products = append(out.Products, query.MemberProductQty{MembershipID: id(row.SellerMembershipID), ProductID: id(row.ProductID), Quantity: row.Quantity})
		}
		return nil
	}
	rows, err := q.BilledProductsByMember(ctx, db.BilledProductsByMemberParams{TenantID: tid, FromAt: from, ToAt: to, MemberIds: planned, ProductIds: products})
	if err != nil {
		return fmt.Errorf("orders targets: billed boxes: %w", err)
	}
	for _, row := range rows {
		out.Products = append(out.Products, query.MemberProductQty{MembershipID: id(row.SellerMembershipID), ProductID: id(row.ProductID), Quantity: row.Quantity})
	}
	return nil
}

func plannedMembers(plans []query.PlanRow) []pgtype.UUID {
	seen := map[string]bool{}
	var out []pgtype.UUID
	for _, p := range plans {
		if seen[p.MembershipID] {
			continue
		}
		seen[p.MembershipID] = true
		if u, err := uuid.Parse(p.MembershipID); err == nil {
			out = append(out, pgconv.PgUUID(u))
		}
	}
	return out
}

// SetMembers satisfies [query.TargetReader].
func (r *TargetReader) SetMembers(ctx context.Context, tenantID tenancy.ID, period string, members []string) (map[string]bool, error) {
	ms, err := pgconv.ParseUUIDs("orders targets: member id", members)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	if len(ms) == 0 {
		return out, nil
	}
	err = r.run(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		rows, err := q.ListMembersWithTargetSet(ctx, db.ListMembersWithTargetSetParams{TenantID: tid, Period: period, MemberIds: ms})
		if err != nil {
			return fmt.Errorf("orders targets: members with a target: %w", err)
		}
		for _, m := range rows {
			out[id(m)] = true
		}
		return nil
	})
	return out, err
}

// History satisfies [query.TargetReader].
func (r *TargetReader) History(ctx context.Context, tenantID tenancy.ID, member, period string) ([]query.HistoryRow, error) {
	m, err := uuid.Parse(member)
	if err != nil {
		return nil, fmt.Errorf("orders targets: parse member id: %w", err)
	}
	var out []query.HistoryRow
	err = r.run(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		rows, err := q.ListTargetPlanHistory(ctx, db.ListTargetPlanHistoryParams{TenantID: tid, MembershipID: pgconv.PgUUID(m), Period: period})
		if err != nil {
			return fmt.Errorf("orders targets: history: %w", err)
		}
		for _, row := range rows {
			h := query.HistoryRow{Version: int(row.Version), ValuePaise: row.ValuePaise, Reason: row.Reason, ChangedAt: pgconv.TimeFromPg(row.ChangedAt)}
			if row.CreatedByMembershipID.Valid {
				h.ChangedBy = id(row.CreatedByMembershipID)
			}
			if err := json.Unmarshal(row.Lines, &h.Lines); err != nil {
				return fmt.Errorf("orders targets: history lines: %w", err)
			}
			out = append(out, h)
		}
		return nil
	})
	return out, err
}
