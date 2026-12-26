package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// TargetPlanRepository is the pgx/sqlc-backed [targetplan.Repository].
type TargetPlanRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

var _ targetplan.Repository = (*TargetPlanRepository)(nil)

// NewTargetPlanRepository wires the repository.
func NewTargetPlanRepository(pool *pgxpool.Pool, tx *pg.Transactor) *TargetPlanRepository {
	return &TargetPlanRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// UpdateByPeriod satisfies [targetplan.Repository]. It joins the surrounding transaction or opens
// a tenant-scoped one (WithinTxPgxTenant binds the GUC: pg.TxScopeTenant).
func (r *TargetPlanRepository) UpdateByPeriod(
	ctx context.Context, tenantID tenancy.ID, period targetplan.Period, members []memberid.ID,
	fn func(map[memberid.ID]*targetplan.Plan) (bool, error),
) error {
	run := func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, tenantID, period, members, fn)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// UpdateByID satisfies [targetplan.Repository].
func (r *TargetPlanRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, planID targetplan.ID, fn func(*targetplan.Plan) (bool, error)) error {
	run := func(ctx context.Context, tx pgx.Tx) error {
		tid, err := uuid.Parse(tenantID.String())
		if err != nil {
			return fmt.Errorf("orders targets: parse tenant id: %w", err)
		}
		pid, err := uuid.Parse(string(planID))
		if err != nil {
			return fmt.Errorf("orders targets: parse plan id: %w", err)
		}
		q := r.q.WithTx(tx)
		row, err := q.LockTargetPlanByID(ctx, db.LockTargetPlanByIDParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(pid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return targetplan.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orders targets: lock plan: %w", err)
		}
		lineRows, err := q.ListLinesOfPlans(ctx, db.ListLinesOfPlansParams{TenantID: pgconv.PgUUID(tid), PlanIds: []pgtype.UUID{row.ID}})
		if err != nil {
			return fmt.Errorf("orders targets: plan lines: %w", err)
		}
		lines := make([]targetplan.Line, 0, len(lineRows))
		for _, l := range lineRows {
			lines = append(lines, targetplan.Line{ProductID: id(l.ProductID), Quantity: l.Quantity})
		}
		p := targetplan.UnmarshalFromDB(targetplan.Snapshot{
			TenantID: tenantID, ID: targetplan.ID(id(row.ID)), MembershipID: memberid.ID(id(row.MembershipID)), Period: targetplan.Period(row.Period),
			ValuePaise: row.ValuePaise, Lines: lines, Version: int(row.Version), UpdatedBy: updatedByOf(row.UpdatedBy),
			UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		})
		persist, err := fn(p)
		if err != nil || !persist {
			return err
		}
		if change := p.TakeChange(); change != nil {
			return r.write(ctx, tx, q, pgconv.PgUUID(tid), p, change, true)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

func (r *TargetPlanRepository) updateOnTx(
	ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, period targetplan.Period, members []memberid.ID,
	fn func(map[memberid.ID]*targetplan.Plan) (bool, error),
) error {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return fmt.Errorf("orders targets: parse tenant id: %w", err)
	}
	pgTenant := pgconv.PgUUID(tid)
	asked := make([]pgtype.UUID, 0, len(members))
	for _, m := range members {
		u, perr := uuid.Parse(m.String())
		if perr != nil {
			return fmt.Errorf("orders targets: parse member id %q: %w", m, perr)
		}
		asked = append(asked, pgconv.PgUUID(u))
	}
	q := r.q.WithTx(tx)
	rows, err := q.LockTargetPlansOfMonth(ctx, db.LockTargetPlansOfMonthParams{TenantID: pgTenant, Period: period.String(), MemberIds: asked})
	if err != nil {
		return fmt.Errorf("orders targets: lock plans: %w", err)
	}
	planIDs := make([]pgtype.UUID, 0, len(rows))
	for _, row := range rows {
		planIDs = append(planIDs, row.ID)
	}
	lineRows, err := q.ListLinesOfPlans(ctx, db.ListLinesOfPlansParams{TenantID: pgTenant, PlanIds: planIDs})
	if err != nil {
		return fmt.Errorf("orders targets: plan lines: %w", err)
	}
	linesOf := map[string][]targetplan.Line{}
	for _, l := range lineRows {
		linesOf[id(l.PlanID)] = append(linesOf[id(l.PlanID)], targetplan.Line{ProductID: id(l.ProductID), Quantity: l.Quantity})
	}
	plans := make(map[memberid.ID]*targetplan.Plan, len(members))
	stored := map[memberid.ID]bool{}
	for _, row := range rows {
		m := memberid.ID(id(row.MembershipID))
		plans[m] = targetplan.UnmarshalFromDB(targetplan.Snapshot{
			TenantID: tenantID, ID: targetplan.ID(id(row.ID)), MembershipID: m, Period: period, ValuePaise: row.ValuePaise,
			Lines: linesOf[id(row.ID)], Version: int(row.Version), UpdatedBy: updatedByOf(row.UpdatedBy),
			UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		})
		stored[m] = true
	}
	for _, m := range members {
		if plans[m] != nil {
			continue
		}
		p, nerr := targetplan.New(tenantID, targetplan.ID(ids.NewV7().String()), m, period)
		if nerr != nil {
			return fmt.Errorf("orders targets: new plan: %w", nerr)
		}
		plans[m] = p
	}
	persist, err := fn(plans)
	if err != nil || !persist {
		return err
	}
	// Written in member order, the order the rows were locked in, so two grids that name the same
	// members in opposite order queue on one another's first insert instead of deadlocking.
	for _, m := range byUUID(members) {
		p := plans[m]
		change := p.TakeChange()
		if change == nil {
			continue
		}
		if err := r.write(ctx, tx, q, pgTenant, p, change, stored[m]); err != nil {
			return err
		}
	}
	return nil
}

// byUUID is members in the order Postgres sorts their ids (the bytes of the uuid), whatever the
// spelling of the text: the order the rows were locked in. The ids were parsed already, so a malformed
// one cannot reach here.
func byUUID(members []memberid.ID) []memberid.ID {
	return slices.SortedFunc(slices.Values(members), func(a, b memberid.ID) int {
		ua, _ := uuid.Parse(a.String())
		ub, _ := uuid.Parse(b.String())
		return bytes.Compare(ua[:], ub[:])
	})
}

// updatedByOf is the member who last changed a plan; "" when platform staff did (NULL).
func updatedByOf(u pgtype.UUID) memberid.ID {
	if !u.Valid {
		return ""
	}
	return memberid.ID(id(u))
}

// insert stores a member-month's first plan. A concurrent first save of the same member-month
// that committed first leaves nothing to insert: that is the same stale read as a version
// conflict, answered with the version now stored (the waiting insert sees the committed row).
func (r *TargetPlanRepository) insert(ctx context.Context, q *db.Queries, tid pgtype.UUID, p *targetplan.Plan, planID, memberID, updatedBy pgtype.UUID) error {
	n, err := q.InsertTargetPlan(ctx, db.InsertTargetPlanParams{
		TenantID: tid, ID: planID, MembershipID: memberID, Period: p.Period().String(),
		ValuePaise: p.ValuePaise(), Version: int32(p.Version()), //nolint:gosec // a plan's version is a small counter
		UpdatedBy: updatedBy, UpdatedAt: pgconv.PgRequiredTimestamp(p.UpdatedAt()),
	})
	if err != nil {
		return fmt.Errorf("orders targets: write plan: %w", err)
	}
	if n == 1 {
		return nil
	}
	current, err := q.TargetPlanVersion(ctx, db.TargetPlanVersionParams{TenantID: tid, MembershipID: memberID, Period: p.Period().String()})
	if err != nil {
		return fmt.Errorf("orders targets: version after a lost first save: %w", err)
	}
	return &targetplan.StaleError{MembershipID: p.MembershipID(), Period: p.Period(), CurrentVersion: int(current)}
}

func (r *TargetPlanRepository) write(ctx context.Context, tx pgx.Tx, q *db.Queries, tid pgtype.UUID, p *targetplan.Plan, c *targetplan.Change, exists bool) error {
	planID, err := uuid.Parse(string(p.ID()))
	if err != nil {
		return fmt.Errorf("orders targets: parse plan id: %w", err)
	}
	memberID, err := uuid.Parse(p.MembershipID().String())
	if err != nil {
		return fmt.Errorf("orders targets: parse member id: %w", err)
	}
	updatedBy := pgtype.UUID{}
	changedBy := pgtype.UUID{}
	if c.Actor != "" {
		a, aerr := uuid.Parse(c.Actor.String())
		if aerr != nil {
			return fmt.Errorf("orders targets: parse actor id: %w", aerr)
		}
		updatedBy, changedBy = pgconv.PgUUID(a), pgconv.PgUUID(a)
	}
	if exists {
		err = q.UpdateTargetPlan(ctx, db.UpdateTargetPlanParams{
			TenantID: tid, ID: pgconv.PgUUID(planID), ValuePaise: p.ValuePaise(), Version: int32(p.Version()), //nolint:gosec // a plan's version is a small counter
			UpdatedBy: updatedBy, UpdatedAt: pgconv.PgRequiredTimestamp(p.UpdatedAt()),
		})
		if err != nil {
			err = fmt.Errorf("orders targets: write plan: %w", err)
		}
	} else {
		err = r.insert(ctx, q, tid, p, pgconv.PgUUID(planID), pgconv.PgUUID(memberID), updatedBy)
	}
	if err != nil {
		return err
	}
	if err := q.DeleteTargetPlanLines(ctx, db.DeleteTargetPlanLinesParams{TenantID: tid, PlanID: pgconv.PgUUID(planID)}); err != nil {
		return fmt.Errorf("orders targets: clear lines: %w", err)
	}
	hist := make([]query.HistoryLine, 0, len(p.Lines()))
	for _, l := range p.Lines() {
		pid, perr := uuid.Parse(l.ProductID)
		if perr != nil {
			return fmt.Errorf("orders targets: parse product id %q: %w", l.ProductID, perr)
		}
		if err := q.InsertTargetPlanLine(ctx, db.InsertTargetPlanLineParams{TenantID: tid, PlanID: pgconv.PgUUID(planID), ProductID: pgconv.PgUUID(pid), Quantity: l.Quantity, CreatedByMembershipID: changedBy}); err != nil {
			return fmt.Errorf("orders targets: insert line: %w", err)
		}
		hist = append(hist, query.HistoryLine{ProductID: l.ProductID, Quantity: l.Quantity})
	}
	lines, err := json.Marshal(hist)
	if err != nil {
		return fmt.Errorf("orders targets: encode lines: %w", err)
	}
	hid, err := uuid.Parse(ids.NewV7().String())
	if err != nil {
		return fmt.Errorf("orders targets: history id: %w", err)
	}
	if err := q.InsertTargetPlanHistory(ctx, db.InsertTargetPlanHistoryParams{
		TenantID: tid, ID: pgconv.PgUUID(hid), PlanID: pgconv.PgUUID(planID), MembershipID: pgconv.PgUUID(memberID),
		Period: p.Period().String(), Version: int32(p.Version()), //nolint:gosec // a plan's version is a small counter
		ValuePaise: p.ValuePaise(), Lines: lines, CreatedByMembershipID: changedBy, ActSub: c.ActSub, Reason: c.Reason,
		ChangedAt: pgconv.PgRequiredTimestamp(p.UpdatedAt()),
	}); err != nil {
		return fmt.Errorf("orders targets: history: %w", err)
	}
	// the member hears of it: the event leaves in the same transaction (outbox)
	events := p.PullEvents()
	asAny := make([]any, len(events))
	for i, e := range events {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, uuid.UUID(tid.Bytes), asAny)
}
