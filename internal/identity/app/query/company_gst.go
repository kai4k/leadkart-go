package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyReader is the read model of one company as recorded: its profile, statutory identifiers
// and address, which the company questions below ask about ([tenant.ErrNotFound] when it is gone).
type CompanyReader interface {
	GetByID(ctx context.Context, id tenancy.ID) (*tenant.Tenant, error)
}

// CompanyGSTQuery asks for a company's GST facts.
type CompanyGSTQuery struct{ TenantID tenancy.ID }

// CompanyGSTView is a company as taxes see it: its name, the GST state code its GSTIN names (blank
// when it has none: the answer never fills a state from another field, and the asking module
// refuses a sale or purchase with a party's field missing) and whether its address records a state.
type CompanyGSTView struct {
	TenantID        tenancy.ID
	Name            string
	StateCode       string
	GSTIN           string // blank when it has none
	HasAddressState bool
}

// CompanyGSTHandler serves other modules the company's GST state: Identity owns the company record
// and its GSTIN, so the first two digits are read here and never restated by a consumer.
type CompanyGSTHandler struct{ companies CompanyReader }

// NewCompanyGSTHandler wires the handler.
func NewCompanyGSTHandler(c CompanyReader) CompanyGSTHandler {
	if c == nil {
		panic("query: NewCompanyGSTHandler companies required")
	}
	return CompanyGSTHandler{companies: c}
}

// Handle answers the company's GST facts; a company with no GSTIN answers a blank StateCode.
func (h CompanyGSTHandler) Handle(ctx context.Context, q CompanyGSTQuery) (CompanyGSTView, error) {
	if q.TenantID.IsZero() {
		return CompanyGSTView{}, errors.New("company_gst: tenant id required")
	}
	t, err := h.companies.GetByID(ctx, q.TenantID)
	if err != nil {
		return CompanyGSTView{}, fmt.Errorf("company_gst: %w", err)
	}
	out := CompanyGSTView{TenantID: q.TenantID, Name: t.DisplayName(), HasAddressState: t.AdminContact().Address().StateCode() != ""}
	if g := t.Statutory().GST(); !g.IsZero() {
		out.StateCode = fmt.Sprintf("%02d", g.StateCode())
		out.GSTIN = g.String()
	}
	return out, nil
}
