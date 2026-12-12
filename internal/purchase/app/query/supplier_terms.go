package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// SupplierPaymentTerms is a supplier's payment terms as stored: its days and its MSME category.
type SupplierPaymentTerms struct {
	ID               string
	PaymentTermsDays int
	MSMECategory     supplier.MSMECategory
}

// SupplierTermsReader reads the payment terms of the company's suppliers among ids (an id not of the
// company is not answered), through the caller's transaction when ctx carries one.
type SupplierTermsReader interface {
	SupplierTermsByIDs(ctx context.Context, tenantID tenant.ID, ids []string) ([]SupplierPaymentTerms, error)
}

// SupplierTermsQuery asks the terms of a company's suppliers by id.
type SupplierTermsQuery struct {
	TenantID    tenant.ID
	SupplierIDs []string
}

// SupplierTermsHandler answers, per supplier, the days its bill is due after (bill.TermsDays: its
// payment terms, capped for a micro or small supplier): what an opening_bills import works a supplier's
// missing due date out from, the rule a posted bill's due date follows.
//
// Deleted by Task X3: its one caller is Orders' opening_bills bridge; the opening_payables kind reads the
// suppliers' terms from the suppliers' repository.
type SupplierTermsHandler struct {
	r SupplierTermsReader
}

// NewSupplierTermsHandler wires the handler.
func NewSupplierTermsHandler(r SupplierTermsReader) SupplierTermsHandler {
	if r == nil {
		panic("purchase query: NewSupplierTermsHandler reader required")
	}
	return SupplierTermsHandler{r: r}
}

// Handle answers supplier id → the days its bill is due after.
func (h SupplierTermsHandler) Handle(ctx context.Context, q SupplierTermsQuery) (map[string]int, error) {
	out := make(map[string]int, len(q.SupplierIDs))
	if len(q.SupplierIDs) == 0 {
		return out, nil
	}
	got, err := h.r.SupplierTermsByIDs(ctx, q.TenantID, q.SupplierIDs)
	if err != nil {
		return nil, fmt.Errorf("purchase query: supplier terms: %w", err)
	}
	for _, t := range got {
		out[t.ID] = bill.TermsDays(t.PaymentTermsDays, t.MSMECategory.DueDateCapped())
	}
	return out, nil
}
