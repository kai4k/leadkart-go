package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
)

// RateReader reads the list rates a customer's price lists set on one day.
type RateReader interface {
	RatesInForce(ctx context.Context, tenantID tenancy.ID, leadID string, productIDs []string, on time.Time) (pricelist.InForce, error)
}

// ApplicableRatesQuery asks what a quotation to the customer would be priced at today.
type ApplicableRatesQuery struct {
	TenantID       tenancy.ID
	Scope          leadscope.Scope
	CustomerLeadID string
	ProductIDs     []string
}

// ApplicableRatesHandler reads the price-list rates a quotation preview must show.
type ApplicableRatesHandler struct {
	rates  RateReader
	leads  LeadSource
	policy PolicyReader
	now    func() time.Time
}

// NewApplicableRatesHandler wires the handler.
func NewApplicableRatesHandler(rates RateReader, leads LeadSource, policy PolicyReader, now func() time.Time) ApplicableRatesHandler {
	if rates == nil || leads == nil || policy == nil || now == nil {
		panic("query: NewApplicableRatesHandler rates, leads, policy and clock required")
	}
	return ApplicableRatesHandler{rates: rates, leads: leads, policy: policy, now: now}
}

// Handle answers productID → list rate in paise, for the products a price list names; the others
// are priced at the product's own rate.
func (h ApplicableRatesHandler) Handle(ctx context.Context, q ApplicableRatesQuery) (map[string]int64, error) {
	visible, err := leadVisible(ctx, q.Scope, h.leads, q.TenantID, q.CustomerLeadID)
	if err != nil || !visible {
		return nil, err
	}
	p, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return nil, fmt.Errorf("read policy: %w", err)
	}
	today := expiry.BusinessDay(h.now(), p.Policy.Expiry.BusinessDayUTCOffsetMinutes)
	inForce, err := h.rates.RatesInForce(ctx, q.TenantID, q.CustomerLeadID, q.ProductIDs, today)
	if err != nil {
		return nil, fmt.Errorf("rates in force: %w", err)
	}
	out := make(map[string]int64, len(inForce.Rates))
	for productID, rate := range inForce.Rates {
		out[productID] = rate.RatePaise
	}
	return out, nil
}
