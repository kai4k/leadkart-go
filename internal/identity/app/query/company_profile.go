package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyProfileQuery asks for a company as it is printed.
type CompanyProfileQuery struct{ TenantID tenant.ID }

// CompanyProfileView is a company's names, address and statutory numbers as recorded; a part that
// is not recorded is blank. StateCode is the GST state code its GSTIN names, as [CompanyGSTView].
type CompanyProfileView struct {
	LegalName   string
	DisplayName string
	Street      string
	City        string
	District    string
	Pincode     string
	StateCode   string
	GSTIN       string
	PAN         string
}

// CompanyProfileHandler serves other modules the company's letterhead facts.
type CompanyProfileHandler struct{ companies CompanyReader }

// NewCompanyProfileHandler wires the handler.
func NewCompanyProfileHandler(c CompanyReader) CompanyProfileHandler {
	if c == nil {
		panic("query: NewCompanyProfileHandler companies required")
	}
	return CompanyProfileHandler{companies: c}
}

// Handle answers the company's profile ([tenant.ErrNotFound]).
func (h CompanyProfileHandler) Handle(ctx context.Context, q CompanyProfileQuery) (CompanyProfileView, error) {
	if q.TenantID.IsZero() {
		return CompanyProfileView{}, errors.New("company_profile: tenant id required")
	}
	t, err := h.companies.GetByID(ctx, q.TenantID)
	if err != nil {
		return CompanyProfileView{}, fmt.Errorf("company_profile: %w", err)
	}
	a := t.AdminContact().Address()
	out := CompanyProfileView{
		LegalName: t.LegalName(), DisplayName: t.DisplayName(),
		Street: a.Street(), City: a.City(), District: a.District(), Pincode: a.Pincode(),
		PAN: t.Statutory().PAN().String(),
	}
	if g := t.Statutory().GST(); !g.IsZero() {
		out.GSTIN, out.StateCode = g.String(), fmt.Sprintf("%02d", g.StateCode())
	}
	return out, nil
}
