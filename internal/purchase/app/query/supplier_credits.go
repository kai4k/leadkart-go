package query

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// SupplierCredit is one credit of a supplier still to apply (apply-credit spec 2026-12-14): a payment's money on
// account (not cancelled), an opening payable below zero, or an issued debit note with no bill and credit not yet
// applied. NumberSeq is a payment's or a note's number in its company series, Number an opening payable's own;
// Date is the document's date (a payment's paid_on, an opening's bill_date, a note's business day, which the
// handler reads from CreatedAt).
type SupplierCredit struct {
	SourceKind     creditapplication.SourceKind
	SourceID       string
	NumberSeq      int64
	Number         string
	Date           time.Time
	CreatedAt      time.Time
	AvailablePaise int64
}

// SupplierCredits is what stands to the company's credit with one supplier: each credit, oldest date first, and
// their sum (purchase.supplier_on_account_paise reads the same three sets).
type SupplierCredits struct {
	CreditToApplyPaise int64
	Credits            []SupplierCredit
}

// SupplierCreditReader is the read port behind a supplier's credits: the live set, in no order.
type SupplierCreditReader interface {
	SupplierCredits(ctx context.Context, tenantID tenant.ID, supplierID string) ([]SupplierCredit, error)
}

// GetSupplierCreditsQuery is the input of GET /purchase/suppliers/{id}/credits.
type GetSupplierCreditsQuery struct {
	TenantID   tenant.ID
	SupplierID supplier.ID
}

// GetSupplierCreditsHandler reads a supplier's credits to apply.
type GetSupplierCreditsHandler struct {
	repo SupplierGetter
	r    SupplierCreditReader
}

// NewGetSupplierCreditsHandler wires the handler.
func NewGetSupplierCreditsHandler(repo SupplierGetter, r SupplierCreditReader) GetSupplierCreditsHandler {
	return GetSupplierCreditsHandler{repo: repo, r: r}
}

// Handle returns the credits oldest date first (then by id) and their sum; supplier.ErrNotFound for a supplier
// that is not the company's.
func (h GetSupplierCreditsHandler) Handle(ctx context.Context, q GetSupplierCreditsQuery) (SupplierCredits, error) {
	if _, err := h.repo.GetByID(ctx, q.TenantID, q.SupplierID); err != nil {
		return SupplierCredits{}, err
	}
	credits, err := h.r.SupplierCredits(ctx, q.TenantID, q.SupplierID.String())
	if err != nil {
		return SupplierCredits{}, err
	}
	out := SupplierCredits{Credits: make([]SupplierCredit, 0, len(credits))}
	for _, c := range credits {
		if c.SourceKind == creditapplication.SourceDebitNote {
			c.Date = businessDay(c.CreatedAt)
		}
		out.CreditToApplyPaise += c.AvailablePaise
		out.Credits = append(out.Credits, c)
	}
	slices.SortFunc(out.Credits, func(a, b SupplierCredit) int {
		return cmp.Or(a.Date.Compare(b.Date), cmp.Compare(a.SourceID, b.SourceID))
	})
	return out, nil
}

// businessDay is the company's business day at the instant t: the market offset of the company policy, the same
// day the apply command dates a debit note by (its applied_before_document rule).
func businessDay(t time.Time) time.Time {
	return expiry.BusinessDay(t, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)
}
