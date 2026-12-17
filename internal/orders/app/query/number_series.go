package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// IssuedSeriesReader reads what the invoice and credit-note series printed in one financial year:
// each series' last serial and every prefix it printed (cancellation notes print the fixed CN and are
// not a company series). The pg adapter implements it.
type IssuedSeriesReader interface {
	IssuedInYear(ctx context.Context, tenantID tenant.ID, fy invoicenumber.FinancialYear) (commercepolicy.IssuedSeries, error)
}

// NumberSeriesHandler answers company settings' question before a document prefix changes (through
// a port bound at the composition root): what the series printed in the current financial year.
type NumberSeriesHandler struct {
	issued IssuedSeriesReader
	policy PolicyReader
	now    func() time.Time
}

// NewNumberSeriesHandler wires the handler.
func NewNumberSeriesHandler(issued IssuedSeriesReader, policy PolicyReader, now func() time.Time) NumberSeriesHandler {
	if issued == nil || policy == nil || now == nil {
		panic("query: NewNumberSeriesHandler issued, policy and now required")
	}
	return NumberSeriesHandler{issued: issued, policy: policy, now: now}
}

// NumberSeriesQuery asks what the company's series printed in the current financial year.
type NumberSeriesQuery struct {
	TenantID tenant.ID
}

// Handle reads the series of the financial year of the company's business day.
func (h NumberSeriesHandler) Handle(ctx context.Context, q NumberSeriesQuery) (commercepolicy.IssuedSeries, error) {
	if q.TenantID == "" {
		return commercepolicy.IssuedSeries{}, errors.New("number series: tenant id required")
	}
	policy, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return commercepolicy.IssuedSeries{}, fmt.Errorf("number series: %w", err)
	}
	fy := invoicenumber.FinancialYearAt(h.now(), policy.Policy.Expiry.BusinessDayUTCOffsetMinutes)
	issued, err := h.issued.IssuedInYear(ctx, q.TenantID, fy)
	if err != nil {
		return commercepolicy.IssuedSeries{}, fmt.Errorf("number series: %w", err)
	}
	return issued, nil
}
