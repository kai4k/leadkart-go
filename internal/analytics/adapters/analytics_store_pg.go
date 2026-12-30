// Package adapters holds the analytics module's pg repositories.
package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/analytics/adapters/db"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// store is what both repositories share: tenant-scoped transactions under RLS.
type store struct {
	tx *pg.Transactor
	q  *db.Queries
}

// runInTx joins the surrounding transaction, else opens a tenant-scoped one.
func (s store) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(context.Context, *db.Queries, pgtype.UUID) error) error {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return fmt.Errorf("analytics repo: %w", err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, s.q.WithTx(tx), tid) }
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	// TxScopeTenant: the pool hook sets app.tenant_id, so RLS applies to every statement.
	return s.tx.WithinTxPgxTenant(ctx, tenantID, run)
}

// FactStore is the pg [activity.Store].
type FactStore struct{ store }

var _ activity.Store = (*FactStore)(nil)

// NewFactStore wires the store.
func NewFactStore(pool *pgxpool.Pool, tx *pg.Transactor) *FactStore {
	return &FactStore{store{tx: tx, q: db.New(pool)}}
}

// uuidOrNull is s as a uuid; "" is NULL.
func uuidOrNull(what, s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	return pgconv.ParseUUID(what, s)
}

func idText(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return uuid.UUID(u.Bytes).String()
}

// AddMany stores the facts, all of them or none; one already stored stays as it was.
func (s *FactStore) AddMany(ctx context.Context, tenantID tenancy.ID, facts []activity.Fact) error {
	return s.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		for _, f := range facts {
			p := db.InsertFactParams{
				TenantID: tid, Kind: string(f.Kind), Key: f.Key, At: pgconv.PgRequiredTimestamp(f.At), Amount: f.Amount, Detail: f.Detail,
			}
			var err error
			if p.MemberID, err = uuidOrNull("member id", f.MemberID); err != nil {
				return fmt.Errorf("analytics facts: %w", err)
			}
			if p.RefID, err = uuidOrNull("ref id", f.RefID); err != nil {
				return fmt.Errorf("analytics facts: %w", err)
			}
			if p.PartyID, err = uuidOrNull("party id", f.PartyID); err != nil {
				return fmt.Errorf("analytics facts: %w", err)
			}
			if err := q.InsertFact(ctx, p); err != nil {
				return fmt.Errorf("analytics facts: insert %s %s: %w", f.Kind, f.Key, err)
			}
		}
		return nil
	})
}

// ListByWindow satisfies [activity.Store].
func (s *FactStore) ListByWindow(ctx context.Context, tenantID tenancy.ID, from, to time.Time) ([]activity.Fact, error) {
	var out []activity.Fact
	err := s.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		rows, err := q.LoadFacts(ctx, db.LoadFactsParams{TenantID: tid, FromAt: pgconv.PgRequiredTimestamp(from), ToAt: pgconv.PgRequiredTimestamp(to)})
		if err != nil {
			return fmt.Errorf("analytics facts: load: %w", err)
		}
		out = make([]activity.Fact, 0, len(rows))
		for _, r := range rows {
			out = append(out, activity.Fact{
				Kind: activity.Kind(r.Kind), Key: r.Key, At: pgconv.TimeFromPg(r.At).UTC(), Amount: r.Amount, Detail: r.Detail,
				MemberID: idText(r.MemberID), RefID: idText(r.RefID), PartyID: idText(r.PartyID),
			})
		}
		return nil
	})
	return out, err
}

// GetEarliestAt implements [activity.Store].
func (s *FactStore) GetEarliestAt(ctx context.Context, tenantID tenancy.ID) (time.Time, error) {
	var first time.Time
	err := s.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		at, err := q.EarliestFactAt(ctx, tid)
		if err != nil {
			return fmt.Errorf("analytics facts: earliest: %w", err)
		}
		first = pgconv.TimeFromPg(at).UTC()
		return nil
	})
	return first, err
}

// CountOpenOverdue satisfies [activity.Store].
func (s *FactStore) CountOpenOverdue(ctx context.Context, tenantID tenancy.ID, members []string, asOf time.Time) (map[string]int64, error) {
	ids := make([]pgtype.UUID, 0, len(members))
	for _, m := range members {
		id, err := uuidOrNull("member id", m)
		if err != nil {
			return nil, fmt.Errorf("analytics facts: %w", err)
		}
		ids = append(ids, id)
	}
	out := map[string]int64{}
	err := s.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		rows, err := q.CountOpenOverdueReminders(ctx, db.CountOpenOverdueRemindersParams{TenantID: tid, MemberIds: ids, AsOf: pgconv.PgRequiredTimestamp(asOf)})
		if err != nil {
			return fmt.Errorf("analytics facts: open overdue: %w", err)
		}
		for _, r := range rows {
			out[idText(r.MemberID)] = r.N
		}
		return nil
	})
	return out, err
}

// TargetRepository is the pg [activitytarget.Repository].
type TargetRepository struct{ store }

var _ activitytarget.Repository = (*TargetRepository)(nil)

// NewTargetRepository wires the repository.
func NewTargetRepository(pool *pgxpool.Pool, tx *pg.Transactor) *TargetRepository {
	return &TargetRepository{store{tx: tx, q: db.New(pool)}}
}

func plan(tenantID tenancy.ID, member pgtype.UUID, period string, raw []byte, version int32, updatedBy pgtype.UUID, at pgtype.Timestamptz) (*activitytarget.Plan, error) {
	var targets map[string]int64
	if err := json.Unmarshal(raw, &targets); err != nil {
		return nil, fmt.Errorf("analytics targets: decode: %w", err)
	}
	return activitytarget.UnmarshalFromDB(tenantID, idText(member), period, targets, int(version), idText(updatedBy), pgconv.TimeFromPg(at)), nil
}

// ListByPeriods satisfies the grid's read model.
func (r *TargetRepository) ListByPeriods(ctx context.Context, tenantID tenancy.ID, periods []string) ([]*activitytarget.Plan, error) {
	var out []*activitytarget.Plan
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		rows, err := q.ListActivityTargets(ctx, db.ListActivityTargetsParams{TenantID: tid, Periods: periods})
		if err != nil {
			return fmt.Errorf("analytics targets: list: %w", err)
		}
		out = make([]*activitytarget.Plan, 0, len(rows))
		for _, row := range rows {
			p, err := plan(tenantID, row.MembershipID, row.Period, row.Targets, row.Version, row.UpdatedByMembershipID, row.UpdatedAt)
			if err != nil {
				return err
			}
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

// UpdateByID satisfies [activitytarget.Repository].
func (r *TargetRepository) UpdateByID(
	ctx context.Context, tenantID tenancy.ID, period string, members []memberid.ID,
	fn func(map[memberid.ID]*activitytarget.Plan) error,
) error {
	return r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, tid pgtype.UUID) error {
		asked := make([]pgtype.UUID, 0, len(members))
		for _, m := range members {
			u, err := pgconv.ParseUUID("member id", m.String())
			if err != nil {
				return fmt.Errorf("analytics targets: %w", err)
			}
			asked = append(asked, u)
		}
		rows, err := q.LockActivityTargets(ctx, db.LockActivityTargetsParams{TenantID: tid, Period: period, MemberIds: asked})
		if err != nil {
			return fmt.Errorf("analytics targets: lock: %w", err)
		}
		plans := make(map[memberid.ID]*activitytarget.Plan, len(members))
		for _, row := range rows {
			p, err := plan(tenantID, row.MembershipID, row.Period, row.Targets, row.Version, row.UpdatedByMembershipID, row.UpdatedAt)
			if err != nil {
				return err
			}
			plans[memberid.ID(p.MembershipID())] = p
		}
		for _, m := range members {
			if plans[m] == nil {
				p, err := activitytarget.New(tenantID, m.String(), period)
				if err != nil {
					return err
				}
				plans[m] = p
			}
		}
		if err := fn(plans); err != nil {
			return err
		}
		// Written in id order, so two grids naming the same new members cannot deadlock.
		ordered := slices.Clone(members)
		slices.Sort(ordered)
		for _, m := range ordered {
			if err := write(ctx, q, tid, plans[m]); err != nil {
				return err
			}
		}
		return nil
	})
}

func write(ctx context.Context, q *db.Queries, tid pgtype.UUID, p *activitytarget.Plan) error {
	if !p.Dirty() {
		return nil
	}
	member, err := pgconv.ParseUUID("member id", p.MembershipID())
	if err != nil {
		return fmt.Errorf("analytics targets: %w", err)
	}
	by, err := uuidOrNull("actor id", p.UpdatedBy())
	if err != nil {
		return fmt.Errorf("analytics targets: %w", err)
	}
	raw, err := json.Marshal(p.Targets())
	if err != nil {
		return fmt.Errorf("analytics targets: encode: %w", err)
	}
	if p.Version() > 1 {
		return q.UpdateActivityTarget(ctx, db.UpdateActivityTargetParams{
			TenantID: tid, MembershipID: member, Period: p.Period(), Targets: raw, Version: int32(p.Version()), //nolint:gosec // a save counter
			UpdatedBy: by, UpdatedAt: pgconv.PgRequiredTimestamp(p.UpdatedAt()),
		})
	}
	n, err := q.InsertActivityTarget(ctx, db.InsertActivityTargetParams{
		TenantID: tid, MembershipID: member, Period: p.Period(), Targets: raw, Version: 1,
		UpdatedBy: by, UpdatedAt: pgconv.PgRequiredTimestamp(p.UpdatedAt()),
	})
	if err != nil {
		return fmt.Errorf("analytics targets: insert: %w", err)
	}
	if n == 0 { // another first save won: the caller read a version that is no longer current
		return &activitytarget.StaleError{MembershipID: p.MembershipID(), CurrentVersion: 1}
	}
	return nil
}
