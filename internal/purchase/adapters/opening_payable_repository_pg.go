// opening_payable_repository_pg.go — the pgx/sqlc-backed [openingpayable.Repository] (migration
// 20261210040002). A chunk of openings is one multi-row insert (ADR 0080: unnest, never COPY); the row is
// its own payables projection, so a credit application settles it under the supplier's money lock and its row lock.

package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// uqOpeningPayableSourceKey is the unique index a landed key races on (migration 20261212010002).
const uqOpeningPayableSourceKey = "uq_purchase_opening_payables_source_key"

// OpeningPayableRepository is the pgx/sqlc-backed [openingpayable.Repository].
type OpeningPayableRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewOpeningPayableRepository wires the repository.
func NewOpeningPayableRepository(pool *pgxpool.Pool, tx *pg.Transactor) *OpeningPayableRepository {
	return &OpeningPayableRepository{tx: tx, q: db.New(pool)}
}

var _ openingpayable.Repository = (*OpeningPayableRepository)(nil)

// AddMany satisfies [openingpayable.Repository]: one insert of every entry. It joins the transaction on
// ctx (an import chunk's), else runs in its own tenant transaction. A natural key already posted (the
// unique indexes of migrations 20261211000001 and 20261214210001) is [openingpayable.ErrDuplicate].
func (r *OpeningPayableRepository) AddMany(ctx context.Context, tenantID tenancy.ID, ps []*openingpayable.OpeningPayable) error {
	if len(ps) == 0 {
		return nil
	}
	params, err := insertOpeningPayablesParams(tenantID, ps)
	if err != nil {
		return err
	}
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertOpeningPayables(ctx, params); err != nil {
			if isUnique(err, uqOpeningPayableSourceKey) {
				return fmt.Errorf("opening payable repo: insert: %w: %w", openingpayable.ErrSourceKeyTaken, err)
			}
			if isUnique(err, "uq_purchase_opening_payables_bill") || isUnique(err, "uq_purchase_opening_payables_difference") ||
				isUnique(err, "uq_purchase_opening_payables_on_account") {
				return fmt.Errorf("opening payable repo: insert: %w: %w", openingpayable.ErrDuplicate, err)
			}
			return fmt.Errorf("opening payable repo: insert: %w", err)
		}
		var events []openingpayable.Event
		for _, p := range ps {
			events = append(events, p.PullEvents()...)
		}
		return drainEvents(ctx, tx, tenantID, toAny(events))
	})
}

func insertOpeningPayablesParams(tenantID tenancy.ID, ps []*openingpayable.OpeningPayable) (db.InsertOpeningPayablesParams, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertOpeningPayablesParams{}, err
	}
	n := len(ps)
	p := db.InsertOpeningPayablesParams{
		TenantID: tid, Ids: make([]pgtype.UUID, n), SupplierIds: make([]pgtype.UUID, n), Kinds: make([]string, n),
		Numbers: make([]string, n), BillDates: make([]pgtype.Date, n), DueOns: make([]pgtype.Date, n), TermsDays: make([]int32, n),
		HasBillAmount: make([]bool, n), BillAmounts: make([]int64, n), OpenPaise: make([]int64, n), ImportIds: make([]pgtype.UUID, n), SourceKeys: make([]string, n),
		CreatedAts: make([]pgtype.Timestamptz, n), CreatedBys: make([]pgtype.UUID, n), OperatorPersonIds: make([]pgtype.UUID, n),
	}
	for i, o := range ps {
		if o.TenantID() != tenantID {
			return db.InsertOpeningPayablesParams{}, fmt.Errorf("opening payable repo: entry %s belongs to another company", o.ID())
		}
		for _, f := range [...]struct {
			what, v string
			dst     *pgtype.UUID
		}{
			{"opening payable id", o.ID().String(), &p.Ids[i]}, {"supplier id", o.SupplierID(), &p.SupplierIds[i]},
			{"import id", o.ImportID(), &p.ImportIds[i]},
		} {
			if *f.dst, err = pgconv.ParseUUID(f.what, f.v); err != nil {
				return db.InsertOpeningPayablesParams{}, err
			}
		}
		if p.CreatedBys[i], err = optionalUUID("created by", o.CreatedBy().String()); err != nil {
			return db.InsertOpeningPayablesParams{}, err
		}
		if p.OperatorPersonIds[i], err = optionalUUID("operator person id", o.OperatorPersonID()); err != nil {
			return db.InsertOpeningPayablesParams{}, err
		}
		p.Kinds[i], p.Numbers[i] = string(o.Kind()), o.Number()
		p.BillDates[i], p.DueOns[i] = pgconv.PgDate(o.BillDate()), pgconv.PgDate(o.DueOn())
		p.TermsDays[i] = int32(o.TermsDays()) //nolint:gosec // 0..365, checked by the aggregate
		if amount := o.BillAmountPaise(); amount != nil {
			p.HasBillAmount[i], p.BillAmounts[i] = true, *amount
		}
		p.OpenPaise[i] = o.OpenPaise()
		if origin := o.Origin(); origin != nil {
			p.SourceKeys[i] = origin.SourceKey
		}
		p.CreatedAts[i] = pgconv.PgRequiredTimestamp(o.CreatedAt())
	}
	return p, nil
}

// optionalUUID is NULL for "" and the parsed id otherwise.
func optionalUUID(what, s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	return pgconv.ParseUUID(what, s)
}

// GetByID satisfies [openingpayable.Repository]; a malformed id names nothing ([openingpayable.ErrNotFound]).
func (r *OpeningPayableRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id openingpayable.ID) (*openingpayable.OpeningPayable, error) {
	key, err := openingPayableKey(tenantID, id)
	if err != nil {
		return nil, err
	}
	var out *openingpayable.OpeningPayable
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetOpeningPayable(ctx, db.GetOpeningPayableParams(key))
		if qerr != nil {
			return openingPayableLookupErr(qerr)
		}
		out = openingPayableFromRow(row)
		return nil
	})
	return out, err
}

// UpdateByID satisfies [openingpayable.Repository]: the row locked FOR UPDATE, the mutator run, the
// settlement and the number (a bill's missing one, filled once) written when it asks to. It joins the
// caller's transaction (a payment's). A filled number another bill of the supplier holds on that date
// (uq_purchase_opening_payables_bill) is [openingpayable.ErrDuplicate]. The row lock keeps the number's fill and a
// write of the settlement from losing each other's change; a change of the settlement (paid, applied, outstanding) is
// refused unless the transaction holds the supplier's money lock ([ErrMoneyLockNotHeld]).
func (r *OpeningPayableRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id openingpayable.ID, mutator func(*openingpayable.OpeningPayable) (bool, error)) error {
	key, err := openingPayableKey(tenantID, id)
	if err != nil {
		return err
	}
	var before openingMoney
	return runInTxUpdate(ctx, r.tx, tenantID,
		func(ctx context.Context, tx pgx.Tx) (*openingpayable.OpeningPayable, error) {
			row, lerr := r.q.WithTx(tx).GetOpeningPayableForUpdate(ctx, db.GetOpeningPayableForUpdateParams(key))
			if lerr != nil {
				return nil, openingPayableLookupErr(lerr)
			}
			o := openingPayableFromRow(row)
			before = moneyOfOpening(o)
			return o, nil
		},
		mutator,
		func(ctx context.Context, tx pgx.Tx, o *openingpayable.OpeningPayable) error {
			if moneyOfOpening(o) != before {
				if merr := requireMoneyLock(ctx, tx, tenantID, o.SupplierID()); merr != nil {
					return merr
				}
			}
			cancelledBy, err := optionalUUID("cancelled by", o.CancelledBy().String())
			if err != nil {
				return err
			}
			cancelOperator, err := optionalUUID("cancel operator person id", o.CancelOperatorPersonID())
			if err != nil {
				return err
			}
			var reason *string
			if v := o.CancelReason(); v != "" {
				reason = &v
			}
			perr := r.q.WithTx(tx).UpdateOpeningPayable(ctx, db.UpdateOpeningPayableParams{
				PaidPaise: o.PaidPaise(), AppliedPaise: o.AppliedPaise(), OutstandingPaise: o.OutstandingPaise(), Number: o.Number(), Version: o.Version(),
				UpdatedAt: pgconv.PgRequiredTimestamp(o.UpdatedAt()), TenantID: key.TenantID, ID: key.ID,
				CancelledAt: pgconv.PgTimestamp(o.CancelledAt()), CancelReason: reason,
				CancelledByMembershipID: cancelledBy, CancelOperatorPersonID: cancelOperator,
			})
			if isUnique(perr, "uq_purchase_opening_payables_bill") {
				return fmt.Errorf("opening payable repo: update: %w: %w", openingpayable.ErrDuplicate, perr)
			}
			if perr != nil {
				return fmt.Errorf("opening payable repo: update: %w", perr)
			}
			return drainEvents(ctx, tx, tenantID, toAny(o.PullEvents()))
		})
}

// openingMoney is what of an opening payable is its supplier's money: its settlement.
type openingMoney struct{ paid, applied, outstanding int64 }

func moneyOfOpening(o *openingpayable.OpeningPayable) openingMoney {
	return openingMoney{paid: o.PaidPaise(), applied: o.AppliedPaise(), outstanding: o.OutstandingPaise()}
}

type openingPayableKeyOf struct{ TenantID, ID pgtype.UUID }

func openingPayableKey(tenantID tenancy.ID, id openingpayable.ID) (openingPayableKeyOf, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return openingPayableKeyOf{}, err
	}
	oid, err := uuid.Parse(id.String())
	if err != nil {
		return openingPayableKeyOf{}, openingpayable.ErrNotFound
	}
	return openingPayableKeyOf{TenantID: tid, ID: pgconv.PgUUID(oid)}, nil
}

func openingPayableLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return openingpayable.ErrNotFound
	}
	return fmt.Errorf("opening payable repo: get: %w", err)
}

func openingPayableFromRow(row db.PurchaseOpeningPayable) *openingpayable.OpeningPayable {
	return openingpayable.UnmarshalFromDB(openingpayable.Snapshot{
		ID: openingpayable.ID(idStr(row.ID)), TenantID: tenancy.ID(idStr(row.TenantID)), SupplierID: idStr(row.SupplierID),
		Kind: openingpayable.Kind(row.Kind), Number: row.Number, BillDate: pgconv.TimeFromPgDate(row.BillDate),
		DueOn: pgconv.TimeFromPgDate(row.DueOn), TermsDays: int(row.TermsDays), BillAmountPaise: row.BillAmountPaise,
		OpenPaise: row.OpenPaise, PaidPaise: row.PaidPaise, AppliedPaise: row.AppliedPaise, OutstandingPaise: row.OutstandingPaise, ImportID: idStr(row.ImportID),
		Version: row.Version, CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		CreatedBy: memberid.ID(optionalID(row.CreatedByMembershipID)), OperatorPerson: optionalID(row.OperatorPersonID),
		Origin:      openingPayableOrigin(row),
		CancelledAt: pgconv.TimeFromPg(row.CancelledAt), CancelReason: derefText(row.CancelReason),
		CancelledBy: memberid.ID(optionalID(row.CancelledByMembershipID)), CancelOperator: optionalID(row.CancelOperatorPersonID),
	})
}

// ListBillKeys satisfies [openingpayable.Repository].
func (r *OpeningPayableRepository) ListBillKeys(ctx context.Context, tenantID tenancy.ID, supplierIDs []string) ([]openingpayable.Key, error) {
	var out []openingpayable.Key
	if len(supplierIDs) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	sups, err := pgconv.ParseUUIDs("supplier id", supplierIDs)
	if err != nil {
		return nil, err
	}
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListOpeningBillKeys(ctx, db.ListOpeningBillKeysParams{TenantID: tid, SupplierIds: sups})
		if qerr != nil {
			return fmt.Errorf("opening payable repo: list bill keys: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, openingpayable.KeyOf(pgconv.UUIDFromPg(row.SupplierID).String(), openingpayable.KindBill, row.Number,
				pgconv.TimeFromPgDate(row.BillDate)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListIDsByKey satisfies [openingpayable.Repository]: one read of every key, in the ambient transaction
// or a tenant-scoped read of its own.
func (r *OpeningPayableRepository) ListIDsByKey(ctx context.Context, tenantID tenancy.ID, keys []openingpayable.Key) (map[openingpayable.Key]openingpayable.ID, error) {
	out := make(map[openingpayable.Key]openingpayable.ID, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	n := len(keys)
	p := db.ListOpeningPayableIDsByKeysParams{TenantID: tid, SupplierIds: make([]pgtype.UUID, n), Kinds: make([]string, n),
		Numbers: make([]string, n), BillDates: make([]pgtype.Date, n)}
	for i, k := range keys {
		if p.SupplierIds[i], err = pgconv.ParseUUID("supplier id", k.SupplierID); err != nil {
			return nil, err
		}
		p.Kinds[i], p.Numbers[i], p.BillDates[i] = string(k.Kind), k.Number, pgconv.PgDate(k.BillDate) // a difference's date is NULL
	}
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListOpeningPayableIDsByKeys(ctx, p)
		if qerr != nil {
			return fmt.Errorf("opening payable repo: list ids by key: %w", qerr)
		}
		for _, row := range rows {
			k := openingpayable.KeyOf(pgconv.UUIDFromPg(row.SupplierID).String(), openingpayable.Kind(row.Kind), row.Number,
				pgconv.TimeFromPgDate(row.BillDate))
			out[k] = openingpayable.ID(pgconv.UUIDFromPg(row.ID).String())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// openingPayableOrigin is the origin a row carries; nil for an entry posted without a key.
func openingPayableOrigin(row db.PurchaseOpeningPayable) *bulkimport.Origin {
	if row.SourceKey == nil || !row.ImportID.Valid {
		return nil
	}
	return &bulkimport.Origin{ImportID: pgconv.UUIDFromPg(row.ImportID), SourceKey: *row.SourceKey}
}

// ListIDsBySourceKeys satisfies [openingpayable.Repository]: one read of every key, in the ambient
// transaction or a tenant-scoped read of its own.
func (r *OpeningPayableRepository) ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]openingpayable.Keyed, error) {
	out := make(map[string]openingpayable.Keyed, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListOpeningPayableIDsBySourceKeys(ctx, db.ListOpeningPayableIDsBySourceKeysParams{TenantID: tid, SourceKeys: keys})
		if qerr != nil {
			return fmt.Errorf("opening payable repo: list ids by source key: %w", qerr)
		}
		for _, row := range rows {
			if row.SourceKey != nil {
				out[*row.SourceKey] = openingpayable.Keyed{ID: openingpayable.ID(pgconv.UUIDFromPg(row.ID).String()), ImportID: pgconv.UUIDFromPg(row.ImportID)}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
