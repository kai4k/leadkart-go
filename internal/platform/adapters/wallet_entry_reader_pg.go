package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// WalletEntryReader is the pgx/sqlc read model of a company's allowance statement ([query.WalletEntryReader]). It reads under
// the company's own scope: row level security shows a company its own ledger rows and no other's.
type WalletEntryReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewWalletEntryReader wires the reader.
func NewWalletEntryReader(pool *pgxpool.Pool, tx *pg.Transactor) *WalletEntryReader {
	return &WalletEntryReader{tx: tx, q: db.New(pool)}
}

var _ query.WalletEntryReader = (*WalletEntryReader)(nil)

// ListWalletEntries answers up to limit entries in the sort after the cursor. A declined entry is never listed.
func (r *WalletEntryReader) ListWalletEntries(
	ctx context.Context, tenant leadaccount.TenantID, sort listquery.Sort, f query.WalletEntryFilter, cursor pagination.Cursor, limit int,
) ([]query.WalletEntry, error) {
	tid, err := uuid.Parse(tenant.String())
	if err != nil {
		return nil, fmt.Errorf("wallet entry reader: tenant id: %w", err)
	}
	desc := sort.Desc()
	t, _, id := bound(cursor, desc)
	var out []query.WalletEntry
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenant), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if desc {
			rows, err := q.ListAccountEntriesNewest(ctx, db.ListAccountEntriesNewestParams{
				Tenant: pgconv.PgUUID(tid), Kinds: nilIfEmptySlice(f.Kinds), FromAt: pgconv.PgTimestampPtr(f.From), ToAt: pgconv.PgTimestampPtr(f.To),
				CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), PageSize: pageLimit(limit),
			})
			for _, r := range rows {
				out = append(out, walletEntry(r))
			}
			return err
		}
		rows, err := q.ListAccountEntriesOldest(ctx, db.ListAccountEntriesOldestParams{
			Tenant: pgconv.PgUUID(tid), Kinds: nilIfEmptySlice(f.Kinds), FromAt: pgconv.PgTimestampPtr(f.From), ToAt: pgconv.PgTimestampPtr(f.To),
			CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), PageSize: pageLimit(limit),
		})
		for _, r := range rows {
			out = append(out, walletEntry(db.ListAccountEntriesNewestRow(r)))
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("wallet entry reader: list: %w", err)
	}
	return out, nil
}

// walletEntry maps a row (the two sorts' row types are one shape, converted to this one).
func walletEntry(row db.ListAccountEntriesNewestRow) query.WalletEntry {
	e := query.WalletEntry{
		ID: pgconv.UUIDFromPg(row.ID).String(), Kind: row.Kind, PurchaseID: pgconv.UUIDFromPg(row.PurchaseID).String(),
		AmountPaisa: row.AmountPaisa, ListPricePaisa: row.ListPricePaisa, BalanceAfterPaisa: row.BalanceAfterPaisa,
		AllowanceUsedAfter: int(row.AllowanceUsedAfter), At: pgconv.TimeFromPg(row.At),
	}
	if row.OwnedLeadID.Valid && row.LeadMaskedName != nil {
		e.Lead = &query.WalletEntryLead{ID: pgconv.UUIDFromPg(row.OwnedLeadID).String(), MaskedName: *row.LeadMaskedName, City: deref(row.LeadCity)}
	}
	return e
}
