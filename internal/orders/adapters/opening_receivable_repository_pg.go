// opening_receivable_repository_pg.go — the pgx/sqlc-backed [openingreceivable.Repository] (migration
// 20261210040001). A chunk of openings is one multi-row insert (ADR 0080: unnest, never COPY) and one insert of
// their new receivable rows, in the same transaction: an opening counts in receivables from the moment it is
// posted. Neither recomputes a stored row, so neither takes a customer's money lock (plan 2 Task 3).

package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// OpeningReceivableRepository is the pgx/sqlc-backed [openingreceivable.Repository]: entries are posted, then
// only take a bill's missing number or a cancel (UpdateByID).
// Tenant-scoped (TxScopeTenant semantics): statements filter tenant_id and the transaction binds the
// tenant GUC from the explicit tenant id (WithinTxPgxTenant) so RLS holds.
type OpeningReceivableRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewOpeningReceivableRepository wires the repository.
func NewOpeningReceivableRepository(pool *pgxpool.Pool, tx *pg.Transactor) *OpeningReceivableRepository {
	return &OpeningReceivableRepository{tx: tx, q: db.New(pool)}
}

var _ openingreceivable.Repository = (*OpeningReceivableRepository)(nil)

// AddMany satisfies [openingreceivable.Repository]: one insert of every entry, then their receivables.
// It joins the transaction on ctx (an import chunk's), else runs in its own tenant transaction. A natural
// key already posted (the unique indexes of migrations 20261211000001 and 20261214210001) is [openingreceivable.ErrDuplicate], a
// source key already landed (migration 20261212030002) [openingreceivable.ErrSourceKeyTaken]. The entries'
// Registered facts leave as one batched orders.opening_receivables_posted event, in the same transaction.
func (r *OpeningReceivableRepository) AddMany(ctx context.Context, tenantID tenancy.ID, rs []*openingreceivable.OpeningReceivable) error {
	if len(rs) == 0 {
		return nil
	}
	params, err := insertOpeningReceivablesParams(tenantID, rs)
	if err != nil {
		return err
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := q.InsertOpeningReceivables(ctx, params); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == pg.SQLStateUniqueViolation {
				switch pgErr.ConstraintName {
				case "uq_orders_opening_receivables_bill", "uq_orders_opening_receivables_difference", "uq_orders_opening_receivables_on_account":
					return fmt.Errorf("orders repo: insert opening receivables: %w: %w", openingreceivable.ErrDuplicate, err)
				case "uq_orders_opening_receivables_source_key":
					return fmt.Errorf("orders repo: insert opening receivables: %w: %w", openingreceivable.ErrSourceKeyTaken, err)
				}
			}
			return fmt.Errorf("orders repo: insert opening receivables: %w", err)
		}
		if err := q.InsertOpeningReceivableRows(ctx, db.InsertOpeningReceivableRowsParams{TenantID: params.TenantID, Ids: params.Ids}); err != nil {
			return fmt.Errorf("orders repo: insert opening receivable rows: %w", err)
		}
		return postOpeningReceivables(ctx, tx, rs)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// postOpeningReceivables writes the one batched event of the entries' Registered facts in tx.
func postOpeningReceivables(ctx context.Context, tx pgx.Tx, rs []*openingreceivable.OpeningReceivable) error {
	var facts []openingreceivable.Registered
	for _, o := range rs {
		facts = append(facts, o.PullEvents()...)
	}
	if len(facts) == 0 {
		return nil
	}
	evt, err := integrationevents.OpeningReceivablesPosted(facts, rs[0].CreatedAt())
	if err != nil {
		return fmt.Errorf("orders repo: opening receivables posted event: %w", err)
	}
	return writeOutboxEvents(ctx, tx, evt.TenantID(), []integrationevents.Event{evt})
}

func insertOpeningReceivablesParams(tenantID tenancy.ID, rs []*openingreceivable.OpeningReceivable) (db.InsertOpeningReceivablesParams, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertOpeningReceivablesParams{}, err
	}
	n := len(rs)
	p := db.InsertOpeningReceivablesParams{
		TenantID: tid, Ids: make([]pgtype.UUID, n), CustomerLeadIds: make([]pgtype.UUID, n), Kinds: make([]string, n),
		Numbers: make([]string, n), BillDates: make([]pgtype.Date, n), DueOns: make([]pgtype.Date, n), TermsDays: make([]int32, n),
		HasBillAmount: make([]bool, n), BillAmounts: make([]int64, n), OpenPaise: make([]int64, n), ImportIds: make([]pgtype.UUID, n),
		CreatedAts: make([]pgtype.Timestamptz, n), CreatedBys: make([]pgtype.UUID, n), OperatorPersonIds: make([]pgtype.UUID, n),
		SourceKeys: make([]string, n),
	}
	for i, o := range rs {
		if o.TenantID() != tenantID {
			return db.InsertOpeningReceivablesParams{}, fmt.Errorf("orders repo: opening receivable %s belongs to another company", o.ID())
		}
		for _, f := range [...]struct {
			what, v string
			dst     *pgtype.UUID
		}{
			{"opening receivable id", o.ID().String(), &p.Ids[i]}, {"customer lead id", o.CustomerLeadID(), &p.CustomerLeadIds[i]},
			{"import id", o.ImportID(), &p.ImportIds[i]},
		} {
			if *f.dst, err = pgconv.ParseUUID(f.what, f.v); err != nil {
				return db.InsertOpeningReceivablesParams{}, err
			}
		}
		if p.CreatedBys[i], err = optionalUUID("created by", o.CreatedBy().String()); err != nil {
			return db.InsertOpeningReceivablesParams{}, err
		}
		if p.OperatorPersonIds[i], err = optionalUUID("operator person id", o.OperatorPersonID()); err != nil {
			return db.InsertOpeningReceivablesParams{}, err
		}
		p.Kinds[i], p.Numbers[i] = string(o.Kind()), o.Number()
		p.BillDates[i], p.DueOns[i] = pgconv.PgDate(o.BillDate()), pgconv.PgDate(o.DueOn())
		p.TermsDays[i] = int32(o.TermsDays()) //nolint:gosec // 0..365, checked by the aggregate
		if amount := o.BillAmountPaise(); amount != nil {
			p.HasBillAmount[i], p.BillAmounts[i] = true, *amount
		}
		p.OpenPaise[i] = o.OpenPaise()
		p.SourceKeys[i] = o.Origin().SourceKey // "" for an entry posted by hand: stored NULL
		p.CreatedAts[i] = pgconv.PgRequiredTimestamp(o.CreatedAt())
	}
	return p, nil
}

// GetByID satisfies [openingreceivable.Repository]; a malformed id names nothing ([openingreceivable.ErrNotFound]).
func (r *OpeningReceivableRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id openingreceivable.ID) (*openingreceivable.OpeningReceivable, error) {
	tp, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	oid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, openingreceivable.ErrNotFound
	}
	var out *openingreceivable.OpeningReceivable
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetOpeningReceivable(ctx, db.GetOpeningReceivableParams{TenantID: tp, ID: pgconv.PgUUID(oid)})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return openingreceivable.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders repo: get opening receivable: %w", qerr)
		}
		out = openingReceivableFromRow(row)
		return nil
	})
	return out, err
}

// UpdateByID satisfies [openingreceivable.Repository]: the entry locked FOR NO KEY UPDATE, the mutator
// run, and when it asks to persist, the cancel it recorded or else a bill's filled number written on the entry and
// its receivable row (no recompute), in one tenant transaction (or the caller's). A number another bill of the
// customer holds on that date (uq_orders_opening_receivables_bill) is [openingreceivable.ErrDuplicate].
func (r *OpeningReceivableRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id openingreceivable.ID, mutator func(*openingreceivable.OpeningReceivable) (bool, error)) error {
	tp, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return err
	}
	oid, err := uuid.Parse(id.String())
	if err != nil {
		return openingreceivable.ErrNotFound
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, qerr := q.GetOpeningReceivableForUpdate(ctx, db.GetOpeningReceivableForUpdateParams{TenantID: tp, ID: pgconv.PgUUID(oid)})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return openingreceivable.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders repo: lock opening receivable: %w", qerr)
		}
		o := openingReceivableFromRow(row)
		persist, merr := mutator(o)
		if merr != nil || !persist {
			return merr
		}
		if evt, ok := o.PullCancellation(); ok {
			return cancelOpeningReceivable(ctx, tx, q, o, evt)
		}
		n, uerr := q.FillOpeningReceivableNumber(ctx, db.FillOpeningReceivableNumberParams{Number: o.Number(), TenantID: tp, ID: pgconv.PgUUID(oid)})
		var pgErr *pgconn.PgError
		if errors.As(uerr, &pgErr) && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == "uq_orders_opening_receivables_bill" {
			return fmt.Errorf("orders repo: fill opening receivable number: %w: %w", openingreceivable.ErrDuplicate, uerr)
		}
		if uerr != nil {
			return fmt.Errorf("orders repo: fill opening receivable number: %w", uerr)
		}
		if n != 1 {
			return fmt.Errorf("orders repo: fill opening receivable number: %d rows, want the one bill without a number", n)
		}
		set, serr := q.SetOpeningReceivableNumber(ctx, db.SetOpeningReceivableNumberParams{Number: o.Number(), TenantID: tp, ID: pgconv.PgUUID(oid)})
		if serr != nil {
			return fmt.Errorf("orders repo: number the opening receivable row: %w", serr)
		}
		if set != 1 {
			return fmt.Errorf("orders repo: number the opening receivable row: %d rows, want the bill's one", set)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// cancelOpeningReceivable writes a cancel on the entry, takes its receivable row to nothing and queues the fact.
func cancelOpeningReceivable(ctx context.Context, tx pgx.Tx, q *db.Queries, o *openingreceivable.OpeningReceivable, c openingreceivable.Cancelled) error {
	tid, err := pgconv.ParseUUID("tenant id", c.TenantID.String())
	if err != nil {
		return err
	}
	id, err := pgconv.ParseUUID("opening receivable id", c.ReceivableID.String())
	if err != nil {
		return err
	}
	by, err := optionalUUID("cancelled by", o.CancelledBy().String())
	if err != nil {
		return err
	}
	operator, err := optionalUUID("cancel operator person id", o.CancelOperatorPersonID())
	if err != nil {
		return err
	}
	reason := o.CancelReason()
	n, err := q.CancelOpeningReceivable(ctx, db.CancelOpeningReceivableParams{
		CancelledAt: pgconv.PgTimestamp(o.CancelledAt()), CancelReason: &reason,
		CancelledByMembershipID: by, CancelOperatorPersonID: operator, TenantID: tid, ID: id,
	})
	if err != nil {
		return fmt.Errorf("orders repo: cancel opening receivable: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("orders repo: cancel opening receivable: %d rows, want the standing entry", n)
	}
	if n, err = q.ZeroOpeningReceivableRow(ctx, db.ZeroOpeningReceivableRowParams{TenantID: tid, ID: id}); err != nil {
		return fmt.Errorf("orders repo: zero the opening receivable row: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("orders repo: zero the opening receivable row: %d rows, want the entry's one", n)
	}
	evt, err := integrationevents.OpeningReceivableCancelled(c)
	if err != nil {
		return fmt.Errorf("orders repo: opening receivable cancelled event: %w", err)
	}
	return writeOutboxEvents(ctx, tx, evt.TenantID(), []integrationevents.Event{evt})
}

// GetMovedPaise satisfies [openingreceivable.Repository], from the receivable row.
func (r *OpeningReceivableRepository) GetMovedPaise(ctx context.Context, tenantID tenancy.ID, id openingreceivable.ID) (int64, error) {
	o, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return 0, err
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return 0, err
	}
	oid, err := pgconv.ParseUUID("opening receivable id", id.String())
	if err != nil {
		return 0, err
	}
	var moved int64
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).OpeningReceivableBalance(ctx, db.OpeningReceivableBalanceParams{TenantID: tid, OpeningReceivableID: oid})
		if qerr != nil {
			return fmt.Errorf("orders repo: opening receivable balance: %w", qerr)
		}
		moved = o.OpenPaise() - row.OutstandingPaise
		return nil
	})
	return moved, err
}

func openingReceivableFromRow(row db.OrdersOpeningReceivable) *openingreceivable.OpeningReceivable {
	var reason string
	if row.CancelReason != nil {
		reason = *row.CancelReason
	}
	return openingreceivable.UnmarshalFromDB(openingreceivable.Snapshot{
		ID: openingreceivable.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		CustomerLeadID: pgconv.UUIDFromPg(row.CustomerLeadID).String(), Kind: openingreceivable.Kind(row.Kind), Number: row.Number,
		BillDate: pgconv.TimeFromPgDate(row.BillDate), DueOn: pgconv.TimeFromPgDate(row.DueOn), TermsDays: int(row.TermsDays),
		BillAmountPaise: row.BillAmountPaise, OpenPaise: row.OpenPaise, ImportID: pgconv.UUIDFromPg(row.ImportID).String(),
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), CreatedBy: memberid.ID(optionalID(row.CreatedByMembershipID)),
		OperatorPerson: optionalID(row.OperatorPersonID), Origin: originOf(row.SourceKey, row.ImportID),
		CancelledAt: pgconv.TimeFromPg(row.CancelledAt), CancelReason: reason,
		CancelledBy: memberid.ID(optionalID(row.CancelledByMembershipID)), CancelOperator: optionalID(row.CancelOperatorPersonID),
	})
}

// ListIDsByKey satisfies [openingreceivable.Repository]: one read of every key, in the ambient
// transaction or a tenant-scoped read of its own.
func (r *OpeningReceivableRepository) ListIDsByKey(ctx context.Context, tenantID tenancy.ID, keys []openingreceivable.Key) (map[openingreceivable.Key]openingreceivable.ID, error) {
	out := make(map[openingreceivable.Key]openingreceivable.ID, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	n := len(keys)
	p := db.ListOpeningReceivableIDsByKeysParams{TenantID: tid, CustomerLeadIds: make([]pgtype.UUID, n), Kinds: make([]string, n),
		Numbers: make([]string, n), BillDates: make([]pgtype.Date, n)}
	for i, k := range keys {
		if p.CustomerLeadIds[i], err = pgconv.ParseUUID("customer lead id", k.CustomerLeadID); err != nil {
			return nil, err
		}
		p.Kinds[i], p.Numbers[i], p.BillDates[i] = string(k.Kind), k.Number, pgconv.PgDate(k.BillDate) // a difference's date is NULL
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListOpeningReceivableIDsByKeys(ctx, p)
		if qerr != nil {
			return fmt.Errorf("orders repo: list opening receivable ids by key: %w", qerr)
		}
		for _, row := range rows {
			k := openingreceivable.KeyOf(pgconv.UUIDFromPg(row.CustomerLeadID).String(), openingreceivable.Kind(row.Kind), row.Number,
				pgconv.TimeFromPgDate(row.BillDate))
			out[k] = openingreceivable.ID(pgconv.UUIDFromPg(row.ID).String())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// originOf is the origin a stored entry carries: zero when it has no source key (posted by hand).
func originOf(sourceKey *string, importID pgtype.UUID) bulkimport.Origin {
	if sourceKey == nil {
		return bulkimport.Origin{}
	}
	return bulkimport.Origin{ImportID: pgconv.UUIDFromPg(importID), SourceKey: *sourceKey}
}

// ListIDsBySourceKeys satisfies [openingreceivable.Repository]: one read of the entries landed under
// keys, in the ambient transaction or a tenant-scoped read of its own.
func (r *OpeningReceivableRepository) ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]bulkimport.Known, error) {
	out := make(map[string]bulkimport.Known, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListOpeningReceivablesBySourceKeys(ctx, db.ListOpeningReceivablesBySourceKeysParams{TenantID: tid, SourceKeys: keys})
		if qerr != nil {
			return fmt.Errorf("orders repo: list opening receivables by source keys: %w", qerr)
		}
		for _, row := range rows {
			out[row.SourceKey] = bulkimport.Known{RecordID: pgconv.UUIDFromPg(row.ID).String(), ImportID: pgconv.UUIDFromPg(row.ImportID)}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
