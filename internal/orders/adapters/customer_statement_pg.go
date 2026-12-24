package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// CustomerStatement satisfies [query.CustomerStatementReader].
func (r *CreditReader) CustomerStatement(ctx context.Context, tenantID tenancy.ID, customerLeadID string, w query.StatementWindow) (query.StatementFacts, error) {
	var out query.StatementFacts
	tid, lead, err := tenantAndID(tenantID, customerLeadID)
	if err != nil {
		return out, err
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, qerr := q.ListCustomerStatement(ctx, db.ListCustomerStatementParams{
			TenantID: tid, CustomerLeadID: lead, FromDay: pgconv.PgDate(w.From), ToDay: pgconv.PgDate(w.To),
			OffsetMinutes: int32(w.OffsetMinutes), RowLimit: int32(w.MaxLines), //nolint:gosec // a bounded offset and page size
		})
		if qerr != nil {
			return fmt.Errorf("orders credit reads: statement: %w", qerr)
		}
		for _, x := range rows {
			out.BroughtForwardPaise = x.BroughtForwardPaise
			if x.Kind == "" {
				continue // the one row of a range with no entry
			}
			out.Lines = append(out.Lines, query.StatementLine{
				Day: pgconv.TimeFromPgDate(x.Day), Kind: x.Kind, DocumentKind: x.DocumentKind, DocumentID: optionalID(x.DocumentID),
				Number: x.Number, NumberSeq: x.NumberSeq, Reference: x.Reference,
				DebitPaise: x.DebitPaise, CreditPaise: x.CreditPaise, AppliedPaise: x.AppliedPaise,
			})
		}
		bills, qerr := q.ListCustomerStatementOpenBills(ctx, db.ListCustomerStatementOpenBillsParams{
			TenantID: tid, CustomerLeadID: lead, RowLimit: int32(w.MaxBills), //nolint:gosec // a bounded page size
		})
		if qerr != nil {
			return fmt.Errorf("orders credit reads: statement open bills: %w", qerr)
		}
		for _, x := range bills {
			out.OpenBills = append(out.OpenBills, query.StatementBill{
				DocumentKind: x.DocumentKind, DocumentID: optionalID(x.DocumentID), Number: x.InvoiceNumber,
				IssuedAt: pgconv.TimeFromPg(x.IssuedAt), DueOn: pgconv.TimeFromPgDate(x.DueOn),
				AmountPaise: x.BilledPaise, OutstandingPaise: x.OutstandingPaise,
			})
		}
		return nil
	})
	if err != nil {
		return query.StatementFacts{}, err
	}
	return out, nil
}
