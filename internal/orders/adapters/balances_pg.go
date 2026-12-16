// balances_pg.go — the pgx/sqlc-backed [creditapplication.BalanceReader]: what the documents an application write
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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// CreditBalances is the pgx/sqlc-backed [creditapplication.BalanceReader].
type CreditBalances struct {
	tx     *pg.Transactor
	q      *db.Queries
	policy *PolicyReplicaRepository
}

// NewCreditBalances wires the reader.
func NewCreditBalances(pool *pgxpool.Pool, tx *pg.Transactor) *CreditBalances {
	return &CreditBalances{tx: tx, q: db.New(pool), policy: NewPolicyReplicaRepository(pool, tx)}
}

var _ creditapplication.BalanceReader = (*CreditBalances)(nil)

// Balances satisfies [creditapplication.BalanceReader]: each named document's receivable that exists, keyed by its ref,
// and each named invoice issued whose receivable has not opened yet (ReceivableOpening, owing 0, its order's customer).
// An opening's DocumentDate is its bill date and OnAccount says it is an on-account opening (a credit, never a target);
// an invoice's DocumentDate is the business day of its issue at the company's offset (the policy replica). A ref of
// no such document (or a malformed id) is absent. Joins the caller's transaction when there is one (the money lock's).
func (b *CreditBalances) Balances(ctx context.Context, tid tenant.ID, refs []creditapplication.DocRef) (map[creditapplication.DocRef]creditapplication.Balance, error) {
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
	err = b.tx.JoinTxPgxTenant(ctx, tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		v, perr := b.policy.ReadPolicy(ctx, tid)
		if perr != nil {
			return perr
		}
		offset := v.Policy.Expiry.BusinessDayUTCOffsetMinutes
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
				bal.DocumentDate = expiry.BusinessDay(pgconv.TimeFromPg(row.IssuedAt), offset)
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
