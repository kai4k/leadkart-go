// credit_balances_pg.go — the pgx/sqlc-backed [creditapplication.BalanceReader]: what the documents an application write
// names owe, read from the receivables projection in one statement (ListCreditBalances: a probe of the projection's
// key per document, and the opening's own row for its kind and bill date), in the caller's money transaction.

package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// CreditBalances is the pgx/sqlc-backed [creditapplication.BalanceReader].
type CreditBalances struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCreditBalances wires the reader.
func NewCreditBalances(pool *pgxpool.Pool, tx *pg.Transactor) *CreditBalances {
	return &CreditBalances{tx: tx, q: db.New(pool)}
}

var _ creditapplication.BalanceReader = (*CreditBalances)(nil)

// Balances satisfies [creditapplication.BalanceReader]: each named document's receivable that exists, keyed by its ref,
// and each named invoice issued whose receivable has not opened yet (ReceivableOpening, owing 0, its order's customer).
// An invoice's OrderSettling says its order is cancelled and has no settlement yet (frozen, re-review N2/N3).
// An opening's DocumentDate is its bill date and OnAccount says it is an on-account opening (a credit, never a target);
// an invoice's DocumentDate is the business day of its issue at offsetMinutes, the caller's (this read never reads
// the policy). A ref of no such document (or a malformed id) is absent. Joins the caller's transaction when there is
// one (the money lock's).
func (b *CreditBalances) Balances(ctx context.Context, tid tenancy.ID, offsetMinutes int, refs []creditapplication.DocRef) (map[creditapplication.DocRef]creditapplication.Balance, error) {
	out := make(map[creditapplication.DocRef]creditapplication.Balance, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	tenantUUID, err := pgconv.ParseUUID("tenant id", tid.String())
	if err != nil {
		return nil, err
	}
	kinds, ids := make([]string, 0, len(refs)), make([]pgtype.UUID, 0, len(refs))
	for _, ref := range refs {
		id, perr := pgconv.ParseUUID("document id", ref.ID)
		if perr != nil || !ref.Kind.IsValid() {
			continue // names nothing
		}
		kinds, ids = append(kinds, string(ref.Kind)), append(ids, id)
	}
	err = b.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := b.q.WithTx(tx).ListCreditBalances(ctx, db.ListCreditBalancesParams{TenantID: tenantUUID, Kinds: kinds, Ids: ids})
		if qerr != nil {
			return fmt.Errorf("orders repo: credit balances: %w", qerr)
		}
		for _, row := range rows {
			if !row.CustomerLeadID.Valid {
				continue // names no document: no receivable, and no invoice of the company
			}
			ref := creditapplication.DocRef{Kind: creditapplication.TargetKind(row.DocumentKind), ID: optionalID(row.DocumentID)}
			bal := creditapplication.Balance{Ref: ref, PartyID: optionalID(row.CustomerLeadID), OutstandingPaise: row.OutstandingPaise,
				ReceivableOpening: row.ReceivableOpening}
			if ref.Kind == creditapplication.TargetOpening {
				bal.DocumentDate = pgconv.TimeFromPgDate(row.OpeningBillDate)
				bal.OnAccount = row.OpeningKind == string(openingreceivable.KindOnAccount)
			} else {
				bal.DocumentDate = expiry.BusinessDay(pgconv.TimeFromPg(row.IssuedAt), offsetMinutes)
				bal.OrderSettling = row.OrderSettling
			}
			out[ref] = bal
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
