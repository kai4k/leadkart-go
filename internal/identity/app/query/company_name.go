package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyNameQuery asks what a company is called.
type CompanyNameQuery struct{ TenantID tenant.ID }

// CompanyNameHandler serves other modules the company's display name (Home greets the member with
// it); Identity owns the name.
type CompanyNameHandler struct{ companies CompanyReader }

// NewCompanyNameHandler wires the handler.
func NewCompanyNameHandler(c CompanyReader) CompanyNameHandler {
	if c == nil {
		panic("query: NewCompanyNameHandler companies required")
	}
	return CompanyNameHandler{companies: c}
}

// Handle answers the company's display name.
func (h CompanyNameHandler) Handle(ctx context.Context, q CompanyNameQuery) (string, error) {
	if q.TenantID.IsZero() {
		return "", errors.New("company_name: tenant id required")
	}
	t, err := h.companies.GetByID(ctx, q.TenantID)
	if err != nil {
		return "", fmt.Errorf("company_name: %w", err)
	}
	return t.DisplayName(), nil
}
