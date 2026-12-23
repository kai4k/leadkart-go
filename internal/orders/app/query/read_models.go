package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
	GetByID(ctx context.Context, tenantID tenancy.ID, id order.ID) (*order.Order, error)
}

// QuotationLoader loads one quotation.
type QuotationLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id quotation.ID) (*quotation.Quotation, error)
}

// InvoiceLoader loads the invoice of an order.
type InvoiceLoader interface {
	GetByOrderID(ctx context.Context, tenantID tenancy.ID, orderID order.ID) (*invoice.Invoice, error)
}

// PaymentLoader lists the payments an order took.
type PaymentLoader interface {
	ListByOrder(ctx context.Context, tenantID tenancy.ID, orderID order.ID) ([]*payment.Payment, error)
}

// CreditNoteLoader lists the credit notes of an invoice.
type CreditNoteLoader interface {
	ListByInvoice(ctx context.Context, tenantID tenancy.ID, invoiceID invoice.ID) ([]*creditnote.CreditNote, error)
}

// WriteOffLoader lists the write-offs of an order.
type WriteOffLoader interface {
	ListByOrder(ctx context.Context, tenantID tenancy.ID, orderID string, after pagination.Cursor, limit int) ([]*writeoff.WriteOff, error)
}

// ChequeLoader loads one cheque.
type ChequeLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id cheque.ID) (*cheque.Cheque, error)
}

// CustomerAccountLoader loads one customer account.
type CustomerAccountLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, leadID string) (*customeraccount.Account, error)
}

// DepositSlipLoader loads one deposit slip.
type DepositSlipLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id depositslip.ID) (*depositslip.Slip, error)
}

// OpeningReceivableLoader loads one opening receivable.
type OpeningReceivableLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id openingreceivable.ID) (*openingreceivable.OpeningReceivable, error)
}

// ApprovalReadModel loads and lists approval requests.
type ApprovalReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id approval.ID) (*approval.Request, error)
	GetLatestForRevision(ctx context.Context, tenantID tenancy.ID, quotationID string, revision int64) (*approval.Request, error)
	ListByFilter(ctx context.Context, tenantID tenancy.ID, f approval.ListFilter) ([]*approval.Request, error)
}

// GateFacts are what an order's advance and dispatch gate are judged on, read together in one tenant transaction.
type GateFacts struct {
	// Payment is the company's payment rules as Orders last learned them.
	Payment commercepolicy.Payment
	// AdvanceRequiredPaise is the advance the order was confirmed against, or before a confirm what the rules ask now.
	AdvanceRequiredPaise int64
	// AdvancePaidPaise is the live money on the order's token.
	AdvancePaidPaise int64
	// InvoicePaidPaise is the money paid on the order's invoice by any route (payments net of returns and refunds, plus
	// customer credit set against it, less its own credit used elsewhere); 0 while its receivable is not open.
	InvoicePaidPaise int64
	Waived           bool
	// OutstandingPaise is what the order's invoice still owes, nil while its receivable is not open.
	OutstandingPaise *int64
	// ChequesInHandPaise is the order's share of the cheques in hand or deposited.
	ChequesInHandPaise int64
}

// GateFactsReader reads an order's [GateFacts]; the pg adapter joins the transaction on ctx.
type GateFactsReader interface {
	GateFacts(ctx context.Context, tid tenancy.ID, o *order.Order) (GateFacts, error)
}
