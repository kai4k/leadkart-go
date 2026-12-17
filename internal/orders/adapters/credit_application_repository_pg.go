// credit_application_repository_pg.go — the pgx/sqlc-backed [creditapplication.Repository] (migration 20261217010001).
// Append-only: a write is one multi-row insert of its entries, the recompute of the receivable of every invoice and
// opening the entries name (as source or target: its applied in and out are the net of its applications), and its
// events to the outbox, all in the caller's money transaction ([ErrNoTx] outside one), under the customer's money lock
// ([ErrMoneyLockNotHeld] otherwise). An entry is never updated or deleted.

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
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// uqApplicationReverses is the unique key that lets an application have one reversal.
const uqApplicationReverses = "uq_orders_credit_applications_reverses"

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

// Add satisfies [creditapplication.Repository]: in the caller's transaction, under the money lock of the batch's
// customer, one insert of the entries, the receivables of the invoices and openings they name recomputed (each refresh
// checks the lock of the customer it wrote), and the events to the outbox. A second reversal of one application is
// [creditapplication.ErrAlreadyReversed] and writes nothing.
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
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	if err := requireMoneyLocks(ctx, tx, params.TenantID, params.PartyIds); err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	if err := q.InsertCreditApplications(ctx, params); err != nil {
		if isUniqueViolation(err, uqApplicationReverses) {
			return fmt.Errorf("credit application repo: insert: %w: %w", creditapplication.ErrAlreadyReversed, err)
		}
		return fmt.Errorf("credit application repo: insert: %w", err)
	}
	if err := refreshNamedDocuments(ctx, tx, q, params.TenantID, apps); err != nil {
		return err
	}
	return drainCreditApplicationEvents(ctx, tx, params.TenantID, b)
}

// refreshNamedDocuments recomputes the receivable of every invoice and opening the entries name as source or target
// (a receipt source has none), each once: the invoices by their orders, the openings in one statement.
func refreshNamedDocuments(ctx context.Context, tx pgx.Tx, q *db.Queries, tenantID pgtype.UUID, apps []*creditapplication.Application) error {
	var invoices, openings []string
	add := func(kind, id string) {
		switch kind {
		case string(creditapplication.TargetInvoice):
			invoices = append(invoices, id)
		case string(creditapplication.TargetOpening):
			openings = append(openings, id)
		}
	}
	for _, a := range apps {
		add(string(a.SourceKind()), a.SourceID())
		add(string(a.TargetKind()), a.TargetID())
	}
	if len(invoices) > 0 {
		ids, err := pgconv.ParseUUIDs("invoice id", compactSorted(invoices))
		if err != nil {
			return err
		}
		orders, err := q.ListOrdersOfInvoices(ctx, db.ListOrdersOfInvoicesParams{TenantID: tenantID, InvoiceIds: ids})
		if err != nil {
			return fmt.Errorf("credit application repo: orders of invoices: %w", err)
		}
		for _, o := range orders {
			if !o.Valid {
				continue // no invoice of the company: nothing to recompute
			}
			if err := refreshReceivable(ctx, tx, tenantID, o); err != nil {
				return err
			}
		}
	}
	if len(openings) > 0 {
		ids, err := pgconv.ParseUUIDs("opening receivable id", compactSorted(openings))
		if err != nil {
			return err
		}
		return refreshOpeningReceivables(ctx, tx, tenantID, ids)
	}
	return nil
}

// compactSorted is ids sorted, each once.
func compactSorted(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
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
			if *f.dst, err = parseIDField(f.what, f.v, f.optional); err != nil {
				return db.InsertCreditApplicationsParams{}, err
			}
		}
		p.SourceKinds[i], p.TargetKinds[i] = string(a.SourceKind()), string(a.TargetKind())
		p.AmountsPaise[i], p.Reasons[i] = a.AmountPaise(), a.Reason()
		p.AppliedOns[i], p.CreatedAts[i] = pgconv.PgDate(a.AppliedOn()), pgconv.PgRequiredTimestamp(a.CreatedAt())
	}
	return p, nil
}

// GetByID satisfies [creditapplication.Repository]: the entry with the id of its reversal; a malformed id names nothing
// ([creditapplication.ErrNotFound]). Joins the caller's transaction when there is one.
func (r *CreditApplicationRepository) GetByID(ctx context.Context, tenantID tenant.ID, id creditapplication.ID) (*creditapplication.Application, error) {
	tid, aid, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return nil, creditapplication.ErrNotFound
	}
	var out *creditapplication.Application
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetCreditApplication(ctx, db.GetCreditApplicationParams{TenantID: tid, ID: aid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return creditapplication.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("credit application repo: get: %w", qerr)
		}
		out = creditApplicationFromRow(row.OrdersCreditApplication, row.ReversedByID)
		return nil
	})
	return out, err
}

// ListLiveBySource satisfies [creditapplication.Repository]: the source's applications neither a reversal nor
// reversed, oldest first. Joins the caller's transaction when there is one.
func (r *CreditApplicationRepository) ListLiveBySource(ctx context.Context, tenantID tenant.ID, sourceID string) ([]*creditapplication.Application, error) {
	tid, sid, err := tenantAndID(tenantID, sourceID)
	if err != nil {
		return nil, err
	}
	out := []*creditapplication.Application{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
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
func creditApplicationFromRow(row db.OrdersCreditApplication, reversedBy pgtype.UUID) *creditapplication.Application {
	return creditapplication.UnmarshalFromDB(creditapplication.Snapshot{
		ID: creditapplication.ID(optionalID(row.ID)), TenantID: tenant.ID(optionalID(row.TenantID)), PartyID: optionalID(row.PartyID),
		SourceKind: creditapplication.SourceKind(row.SourceKind), SourceID: optionalID(row.SourceID),
		TargetKind: creditapplication.TargetKind(row.TargetKind), TargetID: optionalID(row.TargetID), AmountPaise: row.AmountPaise,
		ReversesID: creditapplication.ID(optionalID(row.ReversesID)), Reason: row.Reason, AppliedOn: pgconv.TimeFromPgDate(row.AppliedOn),
		CreatedAt:    pgconv.TimeFromPg(row.CreatedAt),
		Author:       creditapplication.Author{MembershipID: membership.ID(optionalID(row.CreatedByMembershipID)), OperatorPersonID: optionalID(row.OperatorPersonID)},
		ReversedByID: creditapplication.ID(optionalID(reversedBy)),
	})
}

// drainCreditApplicationEvents writes the batch's events to the outbox in the transaction that wrote its entries.
func drainCreditApplicationEvents(ctx context.Context, tx pgx.Tx, tenantID pgtype.UUID, b *creditapplication.Batch) error {
	evs := b.PullEvents()
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, pgconv.UUIDFromPg(tenantID), asAny)
}
