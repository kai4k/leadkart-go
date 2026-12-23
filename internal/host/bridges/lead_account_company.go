package bridges

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// LeadAccountCompany binds the platform's question (what is this registered company called, and its slug) to Identity's
// CompanyIdentityHandler, which owns both. Staff setting an entitlement for a company without a lead account use it to
// create the account.
type LeadAccountCompany struct {
	Query identityquery.CompanyIdentityHandler
}

var _ platformcommand.CompanyNamer = LeadAccountCompany{}

// Company answers the company's name and slug, or [platformcommand.ErrCompanyNotFound].
func (b LeadAccountCompany) Company(ctx context.Context, id leadaccount.TenantID) (platformcommand.CompanyRef, error) {
	ref, err := b.Query.Handle(ctx, identityquery.CompanyIdentityQuery{TenantID: tenancy.ID(id.String())})
	if errors.Is(err, tenant.ErrNotFound) {
		return platformcommand.CompanyRef{}, platformcommand.ErrCompanyNotFound
	}
	if err != nil {
		return platformcommand.CompanyRef{}, err
	}
	return platformcommand.CompanyRef{Name: ref.DisplayName, Slug: ref.Slug}, nil
}
