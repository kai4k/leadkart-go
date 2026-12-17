package invoicenumber

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Allocator returns the next gapless number of a company's series for a kind.
// The series is the financial year of the company's business day at the
// instant at ([FinancialYearAt] at the company's business-day offset, read
// from its commerce policy in the same transaction), so a document issued on
// 1 April 00:00–05:30 IST opens the new year's series.
//
// The pgx adapter runs UPDATE … RETURNING last_used on
// orders.invoice_number_sequences inside the UoW tx from ctx; rollback rolls
// back the increment (ADR 0063 §3). The row is created lazily via
// INSERT … ON CONFLICT DO NOTHING before the UPDATE.
//
// Callers MUST be inside a uow.WithinTx closure; calling outside a tx returns
// an error.
type Allocator interface {
	// Allocate returns the freshly-allocated number of the document issued at
	// at. ctx must carry a UoW tx (pg.TxFromContext); calling outside a tx
	// returns an error.
	Allocate(ctx context.Context, tenantID tenant.ID, at time.Time, kind Kind) (Number, error)
}
