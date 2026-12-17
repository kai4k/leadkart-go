// credit_reads_pg.go — the credit reads (apply credit plan 2 Task 14): the credit-application lists (a customer's, a
// source's, a target's), the numbers of a page's documents, and a customer's credits still to apply.

package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// CreditReader is the pgx/sqlc-backed [query.CreditApplicationReader] and [query.CustomerCreditReader]. Tenant-scoped
// twice: every statement filters tenant_id and the transaction binds the tenant GUC so RLS holds.
type CreditReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCreditReader wires the reader.
func NewCreditReader(pool *pgxpool.Pool, tx *pg.Transactor) *CreditReader {
	return &CreditReader{tx: tx, q: db.New(pool)}
}

var (
	_ query.CreditApplicationReader = (*CreditReader)(nil)
	_ query.CustomerCreditReader    = (*CreditReader)(nil)
)

// ListCreditApplications satisfies [query.CreditApplicationReader]: the statement of the filter set (the handler admits
// exactly one), each on its own index.
func (r *CreditReader) ListCreditApplications(ctx context.Context, tenantID tenant.ID, f query.CreditApplicationFilter, cursor pagination.Cursor,
	limit int) ([]query.CreditApplicationRow, error) {
	key, list, err := creditApplicationList(f)
	if err != nil {
		return nil, err
	}
	tid, id, err := tenantAndID(tenantID, key)
	if err != nil {
		return nil, err
	}
	curAt, curID, err := listCursor(cursor)
	if err != nil {
		return nil, err
	}
	//nolint:gosec // limit is a clamped page size + 1 (at most 201)
	page := creditApplicationPage{tid: tid, id: id, at: pgconv.PgRequiredTimestamp(curAt), cur: pgconv.PgUUID(curID), n: int32(limit)}
	out := []query.CreditApplicationRow{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := list(ctx, r.q.WithTx(tx), page)
		if qerr != nil {
			return fmt.Errorf("orders credit reads: list applications: %w", qerr)
		}
		for _, x := range rows {
			out = append(out, creditApplicationListRow(x))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// creditApplicationPage binds one page of a credit-application list: the company, the filter's id, the keyset and
// the row limit.
type creditApplicationPage struct {
	tid, id pgtype.UUID
	at      pgtype.Timestamptz
	cur     pgtype.UUID
	n       int32
}

// creditApplicationStatement reads one page by one of the three list statements, which answer the same columns.
type creditApplicationStatement func(ctx context.Context, q *db.Queries, p creditApplicationPage) ([]db.ListCreditApplicationsByPartyRow, error)

// creditApplicationList is the filter's id and its statement, the one choice of the list: the handler passes exactly
// one filter, so any other filter is a programming error, never a read of one of the lists.
func creditApplicationList(f query.CreditApplicationFilter) (string, creditApplicationStatement, error) {
	switch {
	case f.PartyID != "" && f.SourceID == "" && f.TargetID == "":
		return f.PartyID, func(ctx context.Context, q *db.Queries, p creditApplicationPage) ([]db.ListCreditApplicationsByPartyRow, error) {
			return q.ListCreditApplicationsByParty(ctx, db.ListCreditApplicationsByPartyParams{TenantID: p.tid, PartyID: p.id, CursorCreatedAt: p.at,
				CursorID: p.cur, RowLimit: p.n})
		}, nil
	case f.SourceID != "" && f.PartyID == "" && f.TargetID == "":
		return f.SourceID, func(ctx context.Context, q *db.Queries, p creditApplicationPage) ([]db.ListCreditApplicationsByPartyRow, error) {
			rows, err := q.ListCreditApplicationsBySource(ctx, db.ListCreditApplicationsBySourceParams{TenantID: p.tid, SourceID: p.id,
				CursorCreatedAt: p.at, CursorID: p.cur, RowLimit: p.n})
			return asPartyRows(rows, func(x db.ListCreditApplicationsBySourceRow) db.ListCreditApplicationsByPartyRow {
				return db.ListCreditApplicationsByPartyRow(x)
			}), err
		}, nil
	case f.TargetID != "" && f.PartyID == "" && f.SourceID == "":
		return f.TargetID, func(ctx context.Context, q *db.Queries, p creditApplicationPage) ([]db.ListCreditApplicationsByPartyRow, error) {
			rows, err := q.ListCreditApplicationsByTarget(ctx, db.ListCreditApplicationsByTargetParams{TenantID: p.tid, TargetID: p.id,
				CursorCreatedAt: p.at, CursorID: p.cur, RowLimit: p.n})
			return asPartyRows(rows, func(x db.ListCreditApplicationsByTargetRow) db.ListCreditApplicationsByPartyRow {
				return db.ListCreditApplicationsByPartyRow(x)
			}), err
		}, nil
	}
	return "", nil, fmt.Errorf("orders credit reads: list applications: the filter names %d of party, source and target, want exactly one",
		countSet(f.PartyID, f.SourceID, f.TargetID))
}

// asPartyRows converts the rows of one list statement to the party list's identical row type.
func asPartyRows[S any](in []S, conv func(S) db.ListCreditApplicationsByPartyRow) []db.ListCreditApplicationsByPartyRow { // arch-test:bare-any-generic — a row-type conversion of sqlc's identical rows.
	out := make([]db.ListCreditApplicationsByPartyRow, 0, len(in))
	for _, x := range in {
		out = append(out, conv(x))
	}
	return out
}

// countSet counts the values given.
func countSet(vs ...string) int {
	n := 0
	for _, v := range vs {
		if v != "" {
			n++
		}
	}
	return n
}

func creditApplicationListRow(x db.ListCreditApplicationsByPartyRow) query.CreditApplicationRow {
	return query.CreditApplicationRow{
		ID: optionalID(x.ID), PartyID: optionalID(x.PartyID), SourceKind: creditapplication.SourceKind(x.SourceKind), SourceID: optionalID(x.SourceID),
		TargetKind: creditapplication.TargetKind(x.TargetKind), TargetID: optionalID(x.TargetID), AmountPaise: x.AmountPaise,
		AppliedOn: pgconv.TimeFromPgDate(x.AppliedOn), ReversesID: optionalID(x.ReversesID), ReversedByID: optionalID(x.ReversedByID), Reason: x.Reason,
		CreatedAt: pgconv.TimeFromPg(x.CreatedAt),
		Author:    creditapplication.Author{MembershipID: membership.ID(optionalID(x.CreatedByMembershipID)), OperatorPersonID: optionalID(x.OperatorPersonID)},
	}
}

// CreditDocumentNumbers satisfies [query.CreditApplicationReader]: one statement, one key probe per document named.
func (r *CreditReader) CreditDocumentNumbers(ctx context.Context, tenantID tenant.ID, docs []query.CreditDocument) (map[query.CreditDocument]string, error) {
	tid, err := pgconv.ParseUUID("orders credit reads: tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	kinds, ids := make([]string, len(docs)), make([]pgtype.UUID, len(docs))
	for i, d := range docs {
		id, err := pgconv.ParseUUID("orders credit reads: document id", d.ID)
		if err != nil {
			return nil, err
		}
		kinds[i], ids[i] = d.Kind, id
	}
	out := make(map[query.CreditDocument]string, len(docs))
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCreditDocumentNumbers(ctx, db.ListCreditDocumentNumbersParams{TenantID: tid, Kinds: kinds, Ids: ids})
		if qerr != nil {
			return fmt.Errorf("orders credit reads: document numbers: %w", qerr)
		}
		for _, x := range rows {
			number := x.Number
			if x.ReceiptSeq > 0 {
				number = documentnumber.Format(documentnumber.KindReceipt, x.ReceiptSeq)
			}
			if number != "" {
				out[query.CreditDocument{Kind: x.DocumentKind, ID: optionalID(x.DocumentID)}] = number
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CustomerCredits satisfies [query.CustomerCreditReader]: the customer's live credits, through the partial indexes.
func (r *CreditReader) CustomerCredits(ctx context.Context, tenantID tenant.ID, customerLeadID string) ([]query.CustomerCredit, error) {
	tid, lead, err := tenantAndID(tenantID, customerLeadID)
	if err != nil {
		return nil, err
	}
	out := []query.CustomerCredit{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCustomerCredits(ctx, db.ListCustomerCreditsParams{TenantID: tid, CustomerLeadID: lead})
		if qerr != nil {
			return fmt.Errorf("orders credit reads: customer credits: %w", qerr)
		}
		for _, x := range rows {
			c := query.CustomerCredit{SourceKind: creditapplication.SourceKind(x.SourceKind), SourceID: optionalID(x.SourceID), Number: x.Number,
				AvailablePaise: x.AvailablePaise, Settling: x.Settling}
			if c.SourceKind == creditapplication.SourceReceipt {
				c.Number = documentnumber.Format(documentnumber.KindReceipt, x.NumberSeq)
			}
			if x.DocOn.Valid {
				c.Date = pgconv.TimeFromPgDate(x.DocOn)
			}
			if x.IssuedAt.Valid {
				c.IssuedAt = pgconv.TimeFromPg(x.IssuedAt)
			}
			out = append(out, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
