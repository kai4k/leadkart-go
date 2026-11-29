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
	return r.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, r.q.WithTx(tx), pgconv.PgUUID(t))
	})
}

// Board satisfies [query.TargetReader].
func (r *TargetReader) Board(ctx context.Context, tenantID tenancy.ID, req query.BoardRequest) (query.BoardData, error) {
	members, err := listLeadIDs(req.Members) // a list of uuids
	if err != nil {
		return query.BoardData{}, err
	}
	out := query.BoardData{Achieved: map[string]int64{}}
	err = r.run(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		products, err := loadPlans(ctx, q, tid, req, members, &out)
		if err != nil {
			return err
		}
		from, to := pgconv.PgRequiredTimestamp(req.From), pgconv.PgRequiredTimestamp(req.To)
		if err := loadAchieved(ctx, q, tid, req, members, from, to, &out); err != nil {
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
	seen := map[string]bool{}
	for _, l := range lines {
		out.Lines = append(out.Lines, query.PlanLineRow{
			MembershipID: id(l.MembershipID), Period: l.Period, ProductID: id(l.ProductID), Quantity: l.Quantity,
		})
		if !seen[id(l.ProductID)] {
			seen[id(l.ProductID)] = true
			products = append(products, l.ProductID)
		}
	}
	return products, nil
}

// loadAchieved reads what each member sold in the window, on the company's basis.
func loadAchieved(ctx context.Context, q *db.Queries, tid pgtype.UUID, req query.BoardRequest, members []pgtype.UUID, from, to pgtype.Timestamptz, out *query.BoardData) error {
	if req.Basis == query.BasisBooked {
		rows, err := q.BookedByMember(ctx, db.BookedByMemberParams{TenantID: tid, FromAt: from, ToAt: to, RestrictMembers: !req.All, MemberIds: members})
		if err != nil {
			return fmt.Errorf("orders targets: booked: %w", err)
		}
		for _, row := range rows {
			out.Achieved[id(row.SellerMembershipID)] = row.Paise
		}
		return nil
	}
	rows, err := q.BilledByMember(ctx, db.BilledByMemberParams{TenantID: tid, FromAt: from, ToAt: to, RestrictMembers: !req.All, MemberIds: members})
	if err != nil {
		return fmt.Errorf("orders targets: billed: %w", err)
	}
	for _, row := range rows {
		out.Achieved[id(row.SellerMembershipID)] = row.Paise
	}
	return nil
}

// loadBoxes reads the boxes the planned members sold of the products their plans name.
func loadBoxes(ctx context.Context, q *db.Queries, tid pgtype.UUID, basis string, planned, products []pgtype.UUID, from, to pgtype.Timestamptz, out *query.BoardData) error {
	if basis == query.BasisBooked {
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

// Goals satisfies [query.TargetReader].
func (r *TargetReader) Goals(ctx context.Context, tenantID tenancy.ID, period string, members []string, all bool) (map[string]int64, error) {
	ms, err := listLeadIDs(members)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	err = r.run(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		plans, err := q.ListTargetPlans(ctx, db.ListTargetPlansParams{
			TenantID: tid, PeriodFrom: period, PeriodTo: period, RestrictMembers: !all, MemberIds: ms,
		})
		if err != nil {
			return fmt.Errorf("orders targets: goals: %w", err)
		}
		for _, p := range plans {
			if p.ValuePaise != nil {
				out[id(p.MembershipID)] = *p.ValuePaise
			}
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
			if row.ChangedByMembershipID.Valid {
				h.ChangedBy = id(row.ChangedByMembershipID)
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
