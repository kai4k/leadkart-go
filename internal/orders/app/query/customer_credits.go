package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// CustomerCredit is one credit of a customer still to apply (apply credit plan 2 Task 14): a receipt's money on account
// (not cancelled, not pending or held for an order), or a receivable below zero (an opening credit, an overpaid invoice).
// Number is as people know it (RCT-0001, the invoice's number, the opening's own, maybe empty). Date is the document's
// date, the one an application of it is checked against: a receipt's received_on, an opening's bill date, an invoice's
// business day of IssuedAt at the company's offset (the handler sets it; the reader leaves it zero).
type CustomerCredit struct {
	SourceKind     creditapplication.SourceKind
	SourceID       string
	Number         string
	Date           time.Time
	IssuedAt       time.Time
	AvailablePaise int64
	// Settling is true for an invoice credit of a cancelled order with no settlement yet: it cannot be a source (409 order_settling).
	Settling bool
}

// CustomerCredits is what stands to the customer's credit: each credit, oldest date first, and their sum, the credit to
// apply (orders.customer_credit_to_apply_paise reads the same two sets).
type CustomerCredits struct {
	CreditToApplyPaise int64
	Credits            []CustomerCredit
}

// CustomerCreditReader is the read port behind a customer's credits: the live set, in no order.
type CustomerCreditReader interface {
	CustomerCredits(ctx context.Context, tenantID tenant.ID, customerLeadID string) ([]CustomerCredit, error)
}

// GetCustomerCreditsQuery is the input of GET /orders/customers/{customerLeadId}/credits.
type GetCustomerCreditsQuery struct {
	TenantID       tenant.ID
	CustomerLeadID string
	Scope          leadscope.Scope
}

// GetCustomerCreditsHandler reads a customer's credits to apply.
type GetCustomerCreditsHandler struct {
	r      CustomerCreditReader
	leads  LeadSource
	policy PolicyReader
}

// NewGetCustomerCreditsHandler wires the handler (WithPolicy required: an invoice's date is its business day).
func NewGetCustomerCreditsHandler(r CustomerCreditReader, leads LeadSource, opts ...Option) GetCustomerCreditsHandler {
	if r == nil || leads == nil {
		panic("query: NewGetCustomerCreditsHandler needs the credits and the leads")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewGetCustomerCreditsHandler needs WithPolicy")
	}
	return GetCustomerCreditsHandler{r: r, leads: leads, policy: st.policy}
}

// Handle returns the credits oldest date first (then by id) and their sum; [ErrCustomerNotFound] for a customer lead
// that is not there or is outside the caller's lead scope.
func (h GetCustomerCreditsHandler) Handle(ctx context.Context, q GetCustomerCreditsQuery) (CustomerCredits, error) {
	if q.TenantID.IsZero() || q.CustomerLeadID == "" {
		return CustomerCredits{}, errors.New("orders get_customer_credits: tenant and customer lead id required")
	}
	// an unknown lead is never visible, whatever the caller's scope (the customer account's rule, review G4 M-1)
	found, visible, err := LeadAccess(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), q.CustomerLeadID)
	if err != nil {
		return CustomerCredits{}, fmt.Errorf("orders get_customer_credits: scope: %w", err)
	}
	if !found || !visible {
		return CustomerCredits{}, ErrCustomerNotFound
	}
	credits, err := h.r.CustomerCredits(ctx, q.TenantID, q.CustomerLeadID)
	if err != nil {
		return CustomerCredits{}, fmt.Errorf("orders get_customer_credits: %w", err)
	}
	out := CustomerCredits{Credits: make([]CustomerCredit, 0, len(credits))}
	offset, read := 0, false
	for _, c := range credits {
		if c.SourceKind == creditapplication.SourceInvoice {
			if !read {
				p, err := h.policy.ReadPolicy(ctx, q.TenantID)
				if err != nil {
					return CustomerCredits{}, fmt.Errorf("orders get_customer_credits: policy: %w", err)
				}
				offset, read = p.Policy.Expiry.BusinessDayUTCOffsetMinutes, true
			}
			c.Date = expiry.BusinessDay(c.IssuedAt, offset)
		}
		out.CreditToApplyPaise += c.AvailablePaise
		out.Credits = append(out.Credits, c)
	}
	slices.SortFunc(out.Credits, func(a, b CustomerCredit) int {
		return cmp.Or(a.Date.Compare(b.Date), cmp.Compare(a.SourceID, b.SourceID))
	})
	return out, nil
}
