// credit_application_repository_pg.go — the pgx/sqlc-backed [creditapplication.Repository] (migration
// 20261215000001). Append-only: a write is one multi-row insert of its entries, and its events drain to the
// outbox in the same transaction; an entry is never updated or deleted.

package adapters

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
)

// uqApplicationReverses is the unique key that lets an application have one reversal.
const uqApplicationReverses = "uq_purchase_credit_applications_reverses"

// CreditApplicationRepository is the pgx/sqlc-backed [creditapplication.Repository].
type CreditApplicationRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCreditApplicationRepository wires the repository.
func NewCreditApplicationRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CreditApplicationRepository {
	return &CreditApplicationRepository{tx: tx, q: db.New(pool)}
}

var _ creditapplication.Repository = (*CreditApplicationRepository)(nil)

// Add satisfies [creditapplication.Repository]: one insert of the batch's entries and its events to the outbox, in
// the transaction on ctx (the settlement's, which moved the source and the targets) or a tenant transaction of its
// own. A second reversal of one application is [creditapplication.ErrAlreadyReversed] and writes nothing. The entries are
// their party's money, so they are refused unless the transaction holds that supplier's money lock
// ([ErrMoneyLockNotHeld]).
func (r *CreditApplicationRepository) Add(ctx context.Context, b *creditapplication.Batch) error {
	apps := b.Applications()
	if len(apps) == 0 {
		return nil
	}
	tenantID := apps[0].TenantID()
	params, err := insertCreditApplicationsParams(tenantID, apps)
	if err != nil {
		return err
	}
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		for _, party := range partiesOf(apps) {
			if err := requireMoneyLock(ctx, tx, tenantID, party); err != nil {
				return err
			}
		}
		if err := r.q.WithTx(tx).InsertCreditApplications(ctx, params); err != nil {
			if isUnique(err, uqApplicationReverses) {
				return fmt.Errorf("credit application repo: insert: %w: %w", creditapplication.ErrAlreadyReversed, err)
			}
			return fmt.Errorf("credit application repo: insert: %w", err)
		}
		return drainEvents(ctx, tx, tenantID, toAny(b.PullEvents()))
	})
}

func insertCreditApplicationsParams(tenantID tenant.ID, apps []*creditapplication.Application) (db.InsertCreditApplicationsParams, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertCreditApplicationsParams{}, err
	}
	n := len(apps)
	p := db.InsertCreditApplicationsParams{
		TenantID: tid, Ids: make([]pgtype.UUID, n), PartyIds: make([]pgtype.UUID, n), SourceKinds: make([]string, n),
		SourceIds: make([]pgtype.UUID, n), TargetKinds: make([]string, n), TargetIds: make([]pgtype.UUID, n), AmountsPaise: make([]int64, n),
		ReversesIds: make([]pgtype.UUID, n), Reasons: make([]string, n), AppliedOns: make([]pgtype.Date, n), CreatedAts: make([]pgtype.Timestamptz, n),
		CreatedBys: make([]pgtype.UUID, n), OperatorPersonIds: make([]pgtype.UUID, n),
	}
	for i, a := range apps {
		if a.TenantID() != tenantID {
			return db.InsertCreditApplicationsParams{}, fmt.Errorf("credit application repo: entry %s belongs to another company", a.ID())
		}
		for _, f := range [...]struct {
			what, v  string
			dst      *pgtype.UUID
			optional bool
		}{
			{"credit application id", a.ID().String(), &p.Ids[i], false}, {"party id", a.PartyID(), &p.PartyIds[i], false},
			{"source id", a.SourceID(), &p.SourceIds[i], false}, {"target id", a.TargetID(), &p.TargetIds[i], false},
			{"reverses id", a.ReversesID().String(), &p.ReversesIds[i], true},
			{"created by", a.Author().MembershipID.String(), &p.CreatedBys[i], true},
			{"operator person id", a.Author().OperatorPersonID, &p.OperatorPersonIds[i], true},
		} {
			if f.optional {
				*f.dst, err = optionalUUID(f.what, f.v)
			} else {
				*f.dst, err = pgconv.ParseUUID(f.what, f.v)
			}
			if err != nil {
				return db.InsertCreditApplicationsParams{}, err
			}
		}
		p.SourceKinds[i], p.TargetKinds[i] = string(a.SourceKind()), string(a.TargetKind())
		p.AmountsPaise[i], p.Reasons[i] = a.AmountPaise(), a.Reason()
		p.AppliedOns[i], p.CreatedAts[i] = pgconv.PgDate(a.AppliedOn()), pgconv.PgRequiredTimestamp(a.CreatedAt())
	}
	return p, nil
}

// GetByID satisfies [creditapplication.Repository]: the entry with the id of its reversal; a malformed id names
// nothing ([creditapplication.ErrNotFound]).
func (r *CreditApplicationRepository) GetByID(ctx context.Context, tenantID tenant.ID, id creditapplication.ID) (*creditapplication.Application, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	aid, err := pgconv.ParseUUID("credit application id", id.String())
	if err != nil {
		return nil, creditapplication.ErrNotFound
	}
	var out *creditapplication.Application
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetCreditApplication(ctx, db.GetCreditApplicationParams{TenantID: tid, ID: aid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return creditapplication.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("credit application repo: get: %w", qerr)
		}
		out = creditApplicationFromRow(row.PurchaseCreditApplication, row.ReversedByID)
		return nil
	})
	return out, err
}

// ListLiveBySource satisfies [creditapplication.Repository]: the source's applications neither a reversal nor
// reversed, in id order.
func (r *CreditApplicationRepository) ListLiveBySource(ctx context.Context, tenantID tenant.ID, sourceID string) ([]*creditapplication.Application, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	sid, err := pgconv.ParseUUID("source id", sourceID)
	if err != nil {
		return nil, err
	}
	out := []*creditapplication.Application{}
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListLiveCreditApplicationsBySource(ctx, db.ListLiveCreditApplicationsBySourceParams{TenantID: tid, SourceID: sid})
		if qerr != nil {
			return fmt.Errorf("credit application repo: list live by source: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, creditApplicationFromRow(row, pgtype.UUID{}))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// creditApplicationFromRow rehydrates an entry; reversedBy is its reversal's id, or NULL while it stands.
func creditApplicationFromRow(row db.PurchaseCreditApplication, reversedBy pgtype.UUID) *creditapplication.Application {
	return creditapplication.UnmarshalFromDB(creditapplication.Snapshot{
		ID: creditapplication.ID(idStr(row.ID)), TenantID: tenant.ID(idStr(row.TenantID)), PartyID: idStr(row.PartyID),
		SourceKind: creditapplication.SourceKind(row.SourceKind), SourceID: idStr(row.SourceID),
		TargetKind: creditapplication.TargetKind(row.TargetKind), TargetID: idStr(row.TargetID), AmountPaise: row.AmountPaise,
		ReversesID: creditapplication.ID(optionalID(row.ReversesID)), Reason: row.Reason, AppliedOn: pgconv.TimeFromPgDate(row.AppliedOn),
		CreatedAt:    pgconv.TimeFromPg(row.CreatedAt),
		Author:       creditapplication.Author{MembershipID: membership.ID(optionalID(row.CreatedByMembershipID)), OperatorPersonID: optionalID(row.OperatorPersonID)},
		ReversedByID: creditapplication.ID(optionalID(reversedBy)),
	})
}

// partiesOf is the distinct parties of apps, in their order (a batch is one party's).
func partiesOf(apps []*creditapplication.Application) []string {
	var out []string
	for _, a := range apps {
		if !slices.Contains(out, a.PartyID()) {
			out = append(out, a.PartyID())
		}
	}
	return out
}
