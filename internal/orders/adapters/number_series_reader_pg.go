package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// NumberSeriesReader reads what the invoice and credit-note series printed in a financial year
// (TxScopeTenant semantics: the GUC is bound from the explicit tenant id).
type NumberSeriesReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ query.IssuedSeriesReader = (*NumberSeriesReader)(nil)

// NewNumberSeriesReader constructs the reader.
func NewNumberSeriesReader(pool *pgxpool.Pool, tx *pg.Transactor) *NumberSeriesReader {
	return &NumberSeriesReader{tx: tx, q: db.New(pool)}
}

// IssuedInYear satisfies [query.IssuedSeriesReader].
func (r *NumberSeriesReader) IssuedInYear(ctx context.Context, tenantID tenant.ID, fy invoicenumber.FinancialYear) (commercepolicy.IssuedSeries, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return commercepolicy.IssuedSeries{}, fmt.Errorf("number series: tenant id: %w", err)
	}
	var out commercepolicy.IssuedSeries
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		serials, qerr := q.ListInvoiceNumberSequencesInYear(ctx, db.ListInvoiceNumberSequencesInYearParams{TenantID: pgconv.PgUUID(tid), FinancialYear: fy.String()})
		if qerr != nil {
			return qerr
		}
		for _, s := range serials {
			switch invoicenumber.Kind(s.Kind) {
			case invoicenumber.KindInvoice:
				out.InvoiceLastSerial = s.LastUsed
			case invoicenumber.KindCreditNote:
				out.CreditNoteLastSerial = s.LastUsed
			}
		}
		prefixes, qerr := q.ListPrintedPrefixesInYear(ctx, db.ListPrintedPrefixesInYearParams{TenantID: pgconv.PgUUID(tid), FinancialYear: fy.String()})
		if qerr != nil {
			return qerr
		}
		for _, p := range prefixes {
			switch invoicenumber.Kind(p.Kind) {
			case invoicenumber.KindInvoice:
				out.InvoicePrefixes = append(out.InvoicePrefixes, p.Prefix)
			case invoicenumber.KindCreditNote:
				out.CreditNotePrefixes = append(out.CreditNotePrefixes, p.Prefix)
			}
		}
		return nil
	})
	if err != nil {
		return commercepolicy.IssuedSeries{}, fmt.Errorf("number series: %w", err)
	}
	return out, nil
}
