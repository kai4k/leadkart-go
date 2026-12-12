package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// The read models the query handlers load records through (a one-method model is a …Loader). Each names only the reads its
// handlers make, so a handler cannot reach a domain Repository's writes; the pg repositories bind
// to them at the composition root (TestArch_QueryHandlersReadThroughReadModels).

// OrderLoader loads one order.
type OrderLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id order.ID) (*order.Order, error)
}

// QuotationLoader loads one quotation.
type QuotationLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id quotation.ID) (*quotation.Quotation, error)
}

// InvoiceLoader loads the invoice of an order.
type InvoiceLoader interface {
	GetByOrderID(ctx context.Context, tenantID tenant.ID, orderID order.ID) (*invoice.Invoice, error)
}

// PaymentReadModel lists the payments an order or an opening receivable took.
type PaymentReadModel interface {
	ListByOrder(ctx context.Context, tenantID tenant.ID, orderID order.ID) ([]*payment.Payment, error)
	ListByOpeningReceivable(ctx context.Context, tenantID tenant.ID, id openingreceivable.ID) ([]*payment.Payment, error)
}

// CreditNoteLoader lists the credit notes of an invoice.
type CreditNoteLoader interface {
	ListByInvoice(ctx context.Context, tenantID tenant.ID, invoiceID invoice.ID) ([]*creditnote.CreditNote, error)
}

// WriteOffLoader lists the write-offs of an order.
type WriteOffLoader interface {
	ListByOrder(ctx context.Context, tenantID tenant.ID, orderID string, after pagination.Cursor, limit int) ([]*writeoff.WriteOff, error)
}

// ChequeLoader loads one cheque.
type ChequeLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id cheque.ID) (*cheque.Cheque, error)
}

// CustomerAccountLoader loads one customer account.
type CustomerAccountLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, leadID string) (*customeraccount.Account, error)
}

// DepositSlipLoader loads one deposit slip.
type DepositSlipLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id depositslip.ID) (*depositslip.Slip, error)
}

// OpeningReceivableLoader loads one opening receivable.
type OpeningReceivableLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id openingreceivable.ID) (*openingreceivable.OpeningReceivable, error)
}

// ApprovalReadModel loads and lists approval requests.
type ApprovalReadModel interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id approval.ID) (*approval.Request, error)
	GetLatestForRevision(ctx context.Context, tenantID tenant.ID, quotationID string, revision int64) (*approval.Request, error)
	ListByFilter(ctx context.Context, tenantID tenant.ID, f approval.ListFilter) ([]*approval.Request, error)
}
