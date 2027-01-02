package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// ErrCreditNoteNotFound is a credit note that does not exist, or one outside the caller's scope.
var ErrCreditNoteNotFound = errors.New("query: credit note not found")

// CreditNoteFinder loads one credit note, and the notes on the same document.
type CreditNoteFinder interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id creditnote.ID) (*creditnote.CreditNote, error)
	ListByInvoice(ctx context.Context, tenantID tenancy.ID, invoiceID invoice.ID) ([]*creditnote.CreditNote, error)
	ListByOpeningReceivable(ctx context.Context, tenantID tenancy.ID, openingID openingreceivable.ID) ([]*creditnote.CreditNote, error)
}

// OpeningBillFinder loads one bill from before the books began here.
type OpeningBillFinder interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id openingreceivable.ID) (*openingreceivable.OpeningReceivable, error)
}

// GetCreditNoteQuery selects one credit note by its id.
type GetCreditNoteQuery struct {
	TenantID     tenancy.ID
	CreditNoteID creditnote.ID
	// Scope is the caller's lead scope, judged on the order of the note's invoice, or the customer of its opening bill.
	Scope leadscope.Scope
}

// CreditNoteDetailView is a credit note with the document it is against.
type CreditNoteDetailView struct {
	CreditNoteView
	Against CreditNoteAgainstView
	// Parties are set on a note against an opening bill only; an invoice's note prints the invoice's.
	Parties invoice.Parties
}

// CreditNoteAgainstView names the document a note credits.
type CreditNoteAgainstView struct {
	Kind   string // "invoice" or "opening_bill"
	ID     string
	Number string
	Date   time.Time
}

// GetCreditNoteHandler runs the single credit-note read.
type GetCreditNoteHandler struct {
	orders   OrderLoader
	invoices InvoiceFinder
	notes    CreditNoteFinder
	openings OpeningBillFinder
	leads    LeadSource
	now      func() time.Time
}

// NewGetCreditNoteHandler wires the handler.
func NewGetCreditNoteHandler(orders OrderLoader, invoices InvoiceFinder, notes CreditNoteFinder, openings OpeningBillFinder, leads LeadSource, opts ...Option) GetCreditNoteHandler {
	if orders == nil || invoices == nil || notes == nil || openings == nil || leads == nil {
		panic("query: NewGetCreditNoteHandler orders, invoices, notes, openings and leads required")
	}
	return GetCreditNoteHandler{orders: orders, invoices: invoices, notes: notes, openings: openings, leads: leads, now: newSettings(opts).now}
}

// Handle returns the note, or [ErrCreditNoteNotFound] (no such note, or one outside the scope: the two are not told
// apart).
func (h GetCreditNoteHandler) Handle(ctx context.Context, q GetCreditNoteQuery) (*CreditNoteDetailView, error) {
	cn, err := h.notes.GetByID(ctx, q.TenantID, q.CreditNoteID)
	if errors.Is(err, creditnote.ErrNotFound) {
		return nil, ErrCreditNoteNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("orders get_credit_note: %w", err)
	}
	if cn.InvoiceID() == "" {
		return h.ofOpeningBill(ctx, q, cn)
	}
	inv, err := h.invoices.GetByID(ctx, q.TenantID, cn.InvoiceID())
	if err != nil {
		return nil, fmt.Errorf("orders get_credit_note: load invoice: %w", err)
	}
	if err := orderVisible(ctx, h.orders, h.leads, q.TenantID, inv.OrderID(), q.Scope); err != nil {
		if errors.Is(err, ErrOrderNotFound) {
			return nil, ErrCreditNoteNotFound
		}
		return nil, fmt.Errorf("orders get_credit_note: %w", err)
	}
	notes, err := h.notes.ListByInvoice(ctx, q.TenantID, inv.ID())
	if err != nil {
		return nil, fmt.Errorf("orders get_credit_note: %w", err)
	}
	return &CreditNoteDetailView{
		CreditNoteView: creditNoteView(inv.OrderID(), cn, notes, h.now()),
		Against:        CreditNoteAgainstView{Kind: "invoice", ID: inv.ID().String(), Number: inv.Number().String(), Date: inv.IssuedAt()},
	}, nil
}

func (h GetCreditNoteHandler) ofOpeningBill(ctx context.Context, q GetCreditNoteQuery, cn *creditnote.CreditNote) (*CreditNoteDetailView, error) {
	bill, err := h.openings.GetByID(ctx, q.TenantID, cn.OpeningReceivableID())
	if err != nil {
		return nil, fmt.Errorf("orders get_credit_note: load opening bill: %w", err)
	}
	visible, err := leadVisible(ctx, q.Scope, h.leads, q.TenantID, bill.CustomerLeadID())
	if err != nil {
		return nil, fmt.Errorf("orders get_credit_note: %w", err)
	}
	if !visible {
		return nil, ErrCreditNoteNotFound
	}
	notes, err := h.notes.ListByOpeningReceivable(ctx, q.TenantID, cn.OpeningReceivableID())
	if err != nil {
		return nil, fmt.Errorf("orders get_credit_note: %w", err)
	}
	return &CreditNoteDetailView{
		CreditNoteView: creditNoteView("", cn, notes, h.now()),
		Against:        CreditNoteAgainstView{Kind: "opening_bill", ID: string(bill.ID()), Number: bill.Number(), Date: bill.BillDate()},
		Parties:        cn.Parties(),
	}, nil
}
