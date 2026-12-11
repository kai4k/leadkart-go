// opening_receivable_repository_pg.go — the pgx/sqlc-backed [openingreceivable.Repository] (migration
// 20261210040001). A chunk of openings is one multi-row insert (ADR 0080: unnest, never COPY) and one
// recompute of their receivables, in the same transaction: an opening counts in receivables from the
// moment it is posted.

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

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// OpeningReceivableRepository is the pgx/sqlc-backed [openingreceivable.Repository]. Append-only.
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
// key already posted (the unique indexes of migration 20261211000001) is [openingreceivable.ErrDuplicate].
func (r *OpeningReceivableRepository) AddMany(ctx context.Context, tenantID tenant.ID, rs []*openingreceivable.OpeningReceivable) error {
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
			if errors.As(err, &pgErr) && pgErr.Code == pg.SQLStateUniqueViolation &&
				(pgErr.ConstraintName == "uq_orders_opening_receivables_bill" || pgErr.ConstraintName == "uq_orders_opening_receivables_difference") {
				return fmt.Errorf("orders repo: insert opening receivables: %w: %w", openingreceivable.ErrDuplicate, err)
			}
			return fmt.Errorf("orders repo: insert opening receivables: %w", err)
		}
		return refreshOpeningReceivables(ctx, q, params.TenantID, params.Ids)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), run)
}

func insertOpeningReceivablesParams(tenantID tenant.ID, rs []*openingreceivable.OpeningReceivable) (db.InsertOpeningReceivablesParams, error) {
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
		p.CreatedAts[i] = pgconv.PgRequiredTimestamp(o.CreatedAt())
	}
	return p, nil
}

// GetByID satisfies [openingreceivable.Repository]; a malformed id names nothing ([openingreceivable.ErrNotFound]).
func (r *OpeningReceivableRepository) GetByID(ctx context.Context, tenantID tenant.ID, id openingreceivable.ID) (*openingreceivable.OpeningReceivable, error) {
	tp, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	oid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, openingreceivable.ErrNotFound
	}
	var out *openingreceivable.OpeningReceivable
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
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

func openingReceivableFromRow(row db.OrdersOpeningReceivable) *openingreceivable.OpeningReceivable {
	return openingreceivable.UnmarshalFromDB(openingreceivable.Snapshot{
		ID: openingreceivable.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		CustomerLeadID: pgconv.UUIDFromPg(row.CustomerLeadID).String(), Kind: openingreceivable.Kind(row.Kind), Number: row.Number,
		BillDate: pgconv.TimeFromPgDate(row.BillDate), DueOn: pgconv.TimeFromPgDate(row.DueOn), TermsDays: int(row.TermsDays),
		BillAmountPaise: row.BillAmountPaise, OpenPaise: row.OpenPaise, ImportID: pgconv.UUIDFromPg(row.ImportID).String(),
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), CreatedBy: membership.ID(optionalID(row.CreatedByMembershipID)),
		OperatorPerson: optionalID(row.OperatorPersonID),
	})
}

// ListIDsByKey satisfies [openingreceivable.Repository]: one read of every key, in the ambient
// transaction or a tenant-scoped read of its own.
func (r *OpeningReceivableRepository) ListIDsByKey(ctx context.Context, tenantID tenant.ID, keys []openingreceivable.Key) (map[openingreceivable.Key]openingreceivable.ID, error) {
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
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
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
