package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
)

// ErrCreditNoteNotFound is a credit note that does not exist, or one outside the caller's scope.
var ErrCreditNoteNotFound = errors.New("query: credit note not found")

// CreditNoteFinder loads one credit note.
type CreditNoteFinder interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id creditnote.ID) (*creditnote.CreditNote, error)
}

// GetCreditNoteQuery selects one credit note by its id.
type GetCreditNoteQuery struct {
	TenantID     tenancy.ID
	CreditNoteID creditnote.ID
	// Scope is the caller's lead scope, judged on the order of the note's invoice.
	Scope leadscope.Scope
}

// CreditNoteDetailView is a credit note with the document it is against.
type CreditNoteDetailView struct {
	CreditNoteView
	Against CreditNoteAgainstView
}

// CreditNoteAgainstView names the document a note credits.
type CreditNoteAgainstView struct {
	Kind   string // "invoice"
	ID     string
	Number string
	Date   time.Time
}

// GetCreditNoteHandler runs the single credit-note read.
type GetCreditNoteHandler struct {
	orders   OrderLoader
	invoices InvoiceFinder
	notes    CreditNoteFinder
	leads    LeadSource
}

// NewGetCreditNoteHandler wires the handler.
func NewGetCreditNoteHandler(orders OrderLoader, invoices InvoiceFinder, notes CreditNoteFinder, leads LeadSource) GetCreditNoteHandler {
	if orders == nil || invoices == nil || notes == nil || leads == nil {
		panic("query: NewGetCreditNoteHandler orders, invoices, notes and leads required")
	}
	return GetCreditNoteHandler{orders: orders, invoices: invoices, notes: notes, leads: leads}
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
	if cn.InvoiceID() == "" { // a note on an opening bill has no document of ours; it is read with the bill
		return nil, ErrCreditNoteNotFound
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
	return &CreditNoteDetailView{
		CreditNoteView: creditNoteView(inv.OrderID(), cn),
		Against:        CreditNoteAgainstView{Kind: "invoice", ID: inv.ID().String(), Number: inv.Number().String(), Date: inv.IssuedAt()},
	}, nil
}
