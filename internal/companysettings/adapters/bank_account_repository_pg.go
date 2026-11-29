// bank_account_repository_pg.go — the company's bank accounts (migration 20261130040006).

package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/companysettings/adapters/db"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// BankAccountRepository is the pgx/sqlc-backed [bankaccount.Repository]. Tenant-scoped: every call binds
// app.tenant_id through the transactor (TxScopeTenant semantics), so RLS gates the table.
type BankAccountRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewBankAccountRepository wires the repository.
func NewBankAccountRepository(pool *pgxpool.Pool, tx *pg.Transactor) *BankAccountRepository {
	return &BankAccountRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var (
	_ bankaccount.Repository  = (*BankAccountRepository)(nil)
	_ query.BankAccountReader = (*BankAccountRepository)(nil)
)

// runInTx joins the transaction on ctx, else runs fn in a fresh tenant-scoped one.
func (r *BankAccountRepository) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), fn)
}

func parseIDs(tenantID tenant.ID, id bankaccount.ID) (uuid.UUID, uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("bank account repo: parse tenant id: %w", err)
	}
	aid, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("bank account repo: parse id: %w", err)
	}
	return tid, aid, nil
}

func rowToAccount(row db.CompanysettingsBankAccount) *bankaccount.Account {
	return bankaccount.UnmarshalFromDB(bankaccount.Snapshot{
		ID: bankaccount.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Fields: bankaccount.Fields{Name: row.Name, Bank: row.Bank, Branch: row.Branch, IFSC: row.Ifsc, AccountNumber: row.AccountNumber},
		Active: row.Active, CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		CreatedBy: membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
	})
}

// Add stores a new account.
func (r *BankAccountRepository) Add(ctx context.Context, a *bankaccount.Account) error {
	tid, aid, err := parseIDs(a.TenantID(), a.ID())
	if err != nil {
		return err
	}
	by, err := uuid.Parse(a.CreatedBy().String())
	if err != nil {
		return fmt.Errorf("bank account repo: parse creator: %w", err)
	}
	f := a.Fields()
	return r.runInTx(ctx, a.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		return r.q.WithTx(tx).InsertBankAccount(ctx, db.InsertBankAccountParams{
			ID: pgconv.PgUUID(aid), TenantID: pgconv.PgUUID(tid), Name: f.Name, Bank: f.Bank, Branch: f.Branch, Ifsc: f.IFSC,
			AccountNumber: f.AccountNumber, Active: a.Active(), CreatedAt: pgconv.PgRequiredTimestamp(a.CreatedAt()),
			UpdatedAt: pgconv.PgRequiredTimestamp(a.UpdatedAt()), CreatedBy: pgconv.PgUUID(by),
		})
	})
}

// GetByID returns the account or [bankaccount.ErrNotFound].
func (r *BankAccountRepository) GetByID(ctx context.Context, tenantID tenant.ID, id bankaccount.ID) (*bankaccount.Account, error) {
	tid, aid, err := parseIDs(tenantID, id)
	if err != nil {
		return nil, err
	}
	var out *bankaccount.Account
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, gerr := r.q.WithTx(tx).GetBankAccount(ctx, db.GetBankAccountParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(aid)})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return bankaccount.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("bank account repo: get: %w", gerr)
		}
		out = rowToAccount(db.CompanysettingsBankAccount(row))
		return nil
	})
	return out, err
}

// UpdateByID runs fn against a row-locked account.
func (r *BankAccountRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id bankaccount.ID, fn func(*bankaccount.Account) (bool, error)) error {
	tid, aid, err := parseIDs(tenantID, id)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, gerr := q.GetBankAccountForUpdate(ctx, db.GetBankAccountForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(aid)})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return bankaccount.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("bank account repo: lock: %w", gerr)
		}
		a := rowToAccount(db.CompanysettingsBankAccount(row))
		persist, ferr := fn(a)
		if ferr != nil || !persist {
			return ferr
		}
		f := a.Fields()
		return q.UpdateBankAccount(ctx, db.UpdateBankAccountParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(aid), Name: f.Name, Bank: f.Bank, Branch: f.Branch, Ifsc: f.IFSC,
			AccountNumber: f.AccountNumber, Active: a.Active(), UpdatedAt: pgconv.PgRequiredTimestamp(a.UpdatedAt()),
		})
	})
}

// ListPage returns the company's accounts newest first after the cursor, at most limit.
func (r *BankAccountRepository) ListPage(ctx context.Context, tenantID tenant.ID, cursor pagination.Cursor, limit int) ([]query.BankAccountView, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("bank account repo: parse tenant id: %w", err)
	}
	params := db.ListBankAccountsPageParams{TenantID: pgconv.PgUUID(tid), RowLimit: int32(limit)} //nolint:gosec // a page size
	if cursor.ID != "" {
		cid, perr := uuid.Parse(cursor.ID)
		if perr != nil {
			return nil, fmt.Errorf("bank account repo: parse cursor id: %w", perr)
		}
		params.HasCursor, params.CursorCreatedAt, params.CursorID = true, pgconv.PgRequiredTimestamp(cursor.SortValue), pgconv.PgUUID(cid)
	}
	var out []query.BankAccountView
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, lerr := r.q.WithTx(tx).ListBankAccountsPage(ctx, params)
		if lerr != nil {
			return fmt.Errorf("bank account repo: list: %w", lerr)
		}
		for _, row := range rows {
			out = append(out, query.ViewOfBankAccount(rowToAccount(db.CompanysettingsBankAccount(row))))
		}
		return nil
	})
	return out, err
}
