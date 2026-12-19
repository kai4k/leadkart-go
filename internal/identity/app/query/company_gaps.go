package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyGapsQuery asks what a company's profile misses.
type CompanyGapsQuery struct{ TenantID tenant.ID }

// CompanyGapsHandler serves Home's data-completeness question (what does this company's profile
// miss) from the tenant, which owns the rule ([tenant.Tenant.MissingFields]: the GSTIN blocks
// quoting, invoicing and purchasing; the address state blocks invoicing), so no consumer restates it.
type CompanyGapsHandler struct {
	companies CompanyReader
	licences  LicenceReadModel
	now       func() time.Time
}

// NewCompanyGapsHandler wires the handler.
func NewCompanyGapsHandler(c CompanyReader, licences LicenceReadModel, now func() time.Time) CompanyGapsHandler {
	if c == nil || licences == nil || now == nil {
		panic("query: NewCompanyGapsHandler companies, licences and now required")
	}
	return CompanyGapsHandler{companies: c, licences: licences, now: now}
}

// Handle answers the company profile's gaps, in the tenant's order.
func (h CompanyGapsHandler) Handle(ctx context.Context, q CompanyGapsQuery) ([]completeness.Gap, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("company_gaps: tenant id required")
	}
	t, err := h.companies.GetByID(ctx, q.TenantID)
	if err != nil {
		return nil, fmt.Errorf("company_gaps: %w", err)
	}
	licensed, err := hasValidLicence(ctx, h.licences, q.TenantID, h.now())
	if err != nil {
		return nil, fmt.Errorf("company_gaps: %w", err)
	}
	return t.MissingFields(licensed), nil
}
