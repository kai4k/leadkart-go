package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// LeadAccountRepository is the pgx/sqlc implementation of [leadaccount.Repository].
//
// The account is one aggregate under one row lock: UpdateByID reads it FOR UPDATE, so two purchases of one
// company charge in turn. Every write is platform-scoped (the lead_accounts RLS admits writes to the platform
// only); a company reads its own row. Outside a UoW tx the repository opens its own platform tx; GetByTenant binds
// the tenant explicitly (ADR 0062), never from ctx, so TestArch_RepoTenantScopedReadsUseTxScopeTenant exempts it.
type LeadAccountRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewLeadAccountRepository wires the repository.
func NewLeadAccountRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LeadAccountRepository {
	return &LeadAccountRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var _ leadaccount.Repository = (*LeadAccountRepository)(nil)

// GetByTenant returns the company's account, or [leadaccount.ErrNotFound].
func (r *LeadAccountRepository) GetByTenant(ctx context.Context, id leadaccount.TenantID) (*leadaccount.LeadAccount, error) {
	tid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("lead account repo: parse tenant id: %w", err)
	}
	var out *leadaccount.LeadAccount
	run := func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetLeadAccount(ctx, pgconv.PgUUID(tid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return leadaccount.ErrNotFound
			}
			return fmt.Errorf("lead account repo: get: %w", err)
		}
		out = accountFromRow(row)
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return out, run(ctx, tx)
	}
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(id), run)
	return out, err
}

// Add stores a company's first account; [leadaccount.ErrExists] when it has one (nothing written).
func (r *LeadAccountRepository) Add(ctx context.Context, a *leadaccount.LeadAccount) error {
	tid, err := uuid.Parse(a.TenantID().String())
	if err != nil {
		return fmt.Errorf("lead account repo: parse tenant id: %w", err)
	}
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		e := a.Entitlement()
		added, err := r.q.WithTx(tx).InsertLeadAccount(ctx, db.InsertLeadAccountParams{
			TenantID: pgconv.PgUUID(tid), CompanyName: a.CompanyName(), CompanySlug: a.CompanySlug(),
			BalancePaisa: a.BalancePaisa(), PricingMode: string(e.Mode), AllowanceTotal: int32Ptr(e.AllowanceTotal),
			AllowanceUsed: toInt32(a.AllowanceUsed()), EndsOn: datePtr(e.EndsOn), DailyCap: int32Ptr(e.DailyCap),
			UsedOn: pgconv.PgDate(a.UsedOn()), UsedToday: toInt32(a.UsedToday()),
			CreatedAt: pgconv.PgRequiredTimestamp(a.CreatedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(a.UpdatedAt()),
			EntitlementSetAt:         pgconv.PgTimestampPtr(a.EntitlementSetAt()),
			EntitlementSetByPersonID: uuidOrNull(a.EntitlementSetBy()),
		})
		if err != nil {
			return fmt.Errorf("lead account repo: insert: %w", err)
		}
		if added == 0 {
			return leadaccount.ErrExists
		}
		return drainAccount(ctx, tx, tid, a)
	})
}

// UpdateByID locks the company's account (FOR UPDATE), runs updateFn and stores the result. The ledger
// entries go in first: a purchase the ledger already answered is [leadaccount.ErrEntryExists] and
// nothing is written, the account row included (ON CONFLICT DO NOTHING does not abort the transaction).
func (r *LeadAccountRepository) UpdateByID(
	ctx context.Context, id leadaccount.TenantID, updateFn func(*leadaccount.LeadAccount) (bool, error),
) error {
	tid, err := uuid.Parse(id.String())
	if err != nil {
		return fmt.Errorf("lead account repo: parse tenant id: %w", err)
	}
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetLeadAccountForUpdate(ctx, pgconv.PgUUID(tid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return leadaccount.ErrNotFound
			}
			return fmt.Errorf("lead account repo: lock: %w", err)
		}
		a := accountFromRow(db.GetLeadAccountRow(row))
		commit, err := updateFn(a)
		if err != nil || !commit {
			return err
		}
		for _, e := range a.PullEntries() {
			entryID := ids.NewV7()
			pid, perr := uuid.Parse(e.PurchaseID)
			if perr != nil {
				return fmt.Errorf("lead account repo: purchase id: %w", perr)
			}
			added, ierr := q.InsertLeadAccountEntry(ctx, db.InsertLeadAccountEntryParams{
				ID: pgconv.PgUUID(entryID), TenantID: pgconv.PgUUID(tid), Kind: string(e.Kind), PurchaseID: pgconv.PgUUID(pid),
				AmountPaisa: e.AmountPaisa, ListPricePaisa: e.ListPricePaisa, BalanceAfterPaisa: e.BalanceAfterPaisa,
				AllowanceUsedAfter: toInt32(e.AllowanceUsedAfter), At: pgconv.PgRequiredTimestamp(e.At), Code: e.Code,
			})
			if ierr != nil {
				return fmt.Errorf("lead account repo: insert entry: %w", ierr)
			}
			if added == 0 {
				return leadaccount.ErrEntryExists
			}
		}
		e := a.Entitlement()
		if _, err := q.UpdateLeadAccount(ctx, db.UpdateLeadAccountParams{
			TenantID: pgconv.PgUUID(tid), CompanyName: a.CompanyName(), BalancePaisa: a.BalancePaisa(),
			PricingMode: string(e.Mode), AllowanceTotal: int32Ptr(e.AllowanceTotal), AllowanceUsed: toInt32(a.AllowanceUsed()),
			EndsOn: datePtr(e.EndsOn), DailyCap: int32Ptr(e.DailyCap), UsedOn: pgconv.PgDate(a.UsedOn()),
			UsedToday: toInt32(a.UsedToday()), UpdatedAt: pgconv.PgRequiredTimestamp(a.UpdatedAt()),
			EntitlementSetAt:         pgconv.PgTimestampPtr(a.EntitlementSetAt()),
			EntitlementSetByPersonID: uuidOrNull(a.EntitlementSetBy()),
		}); err != nil {
			return fmt.Errorf("lead account repo: update: %w", err)
		}
		return drainAccount(ctx, tx, tid, a)
	})
}

// runInTx joins the UoW tx on ctx, else opens a platform tx (every write of the account is the platform's).
func (r *LeadAccountRepository) runInTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, fn)
}

func accountFromRow(row db.GetLeadAccountRow) *leadaccount.LeadAccount {
	e := leadaccount.Entitlement{
		Mode: leadaccount.PricingMode(row.PricingMode), AllowanceTotal: intPtr(row.AllowanceTotal), DailyCap: intPtr(row.DailyCap),
	}
	if row.EndsOn.Valid {
		d := pgconv.TimeFromPgDate(row.EndsOn)
		e.EndsOn = &d
	}
	by := ""
	if row.EntitlementSetByPersonID.Valid {
		by = pgconv.UUIDFromPg(row.EntitlementSetByPersonID).String()
	}
	return leadaccount.UnmarshalFromDB(leadaccount.Snapshot{
		TenantID: leadaccount.TenantID(pgconv.UUIDFromPg(row.TenantID).String()), CompanyName: row.CompanyName,
		CompanySlug: row.CompanySlug, BalancePaisa: row.BalancePaisa, Entitlement: e, AllowanceUsed: int(row.AllowanceUsed),
		UsedOn: pgconv.TimeFromPgDate(row.UsedOn), UsedToday: int(row.UsedToday), Version: row.Version,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		EntitlementSetAt: pgconv.TimePtrFromPg(row.EntitlementSetAt), EntitlementSetBy: by,
	})
}

// drainAccount writes the aggregate's events to the outbox, stamped with its tenant.
func drainAccount(ctx context.Context, tx pgx.Tx, tid uuid.UUID, a *leadaccount.LeadAccount) error {
	evs := a.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, tid, asAny)
}

func int32Ptr(p *int) *int32 {
	if p == nil {
		return nil
	}
	v := int32(*p) //nolint:gosec // G115: validated >= 1 and bounded by the column
	return &v
}

func intPtr(p *int32) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

func datePtr(t *time.Time) pgtype.Date {
	if t == nil {
		return pgtype.Date{}
	}
	return pgconv.PgDate(*t)
}

// uuidOrNull maps "" to NULL; the aggregate validated a set value as a uuid.
func uuidOrNull(s string) pgtype.UUID {
	if s == "" {
		return pgtype.UUID{}
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}
	}
	return pgconv.PgUUID(id)
}

// toInt32 narrows a counter to its integer column: the entitlement bounds the allowance and the cap
// (leadaccount.MaxCount), and the counters grow by one purchase at a time.
func toInt32(n int) int32 {
	return int32(n) //nolint:gosec // G115: a purchase counter, far below the column's range
}

// GetEntryByPurchase returns the account's recorded answer for a purchase, or [leadaccount.ErrEntryNotFound].
func (r *LeadAccountRepository) GetEntryByPurchase(ctx context.Context, id leadaccount.TenantID, purchaseID string) (leadaccount.Entry, error) {
	tid, err := uuid.Parse(id.String())
	if err != nil {
		return leadaccount.Entry{}, fmt.Errorf("lead account repo: parse tenant id: %w", err)
	}
	pid, err := uuid.Parse(purchaseID)
	if err != nil {
		return leadaccount.Entry{}, fmt.Errorf("lead account repo: parse purchase id: %w", err)
	}
	var out leadaccount.Entry
	err = r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetLeadAccountEntryByPurchase(ctx, db.GetLeadAccountEntryByPurchaseParams{TenantID: pgconv.PgUUID(tid), PurchaseID: pgconv.PgUUID(pid)})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return leadaccount.ErrEntryNotFound
			}
			return fmt.Errorf("lead account repo: get entry: %w", err)
		}
		out = leadaccount.Entry{
			TenantID: id, Kind: leadaccount.EntryKind(row.Kind), PurchaseID: purchaseID, AmountPaisa: row.AmountPaisa,
			ListPricePaisa: row.ListPricePaisa, BalanceAfterPaisa: row.BalanceAfterPaisa, AllowanceUsedAfter: int(row.AllowanceUsedAfter),
			At: row.At.Time, Code: row.Code,
		}
		return nil
	})
	return out, err
}
