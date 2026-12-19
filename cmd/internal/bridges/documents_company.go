package bridges

import (
	"context"
	"time"

	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CopyLabels tells the documents module what the company names each copy of a kind (ADR 0085),
// through the Company Settings query. It is the documents module's printdoc.LabelReader.
type CopyLabels struct {
	Labels companysettingsquery.CopyLabelsHandler
}

// CopyLabels answers the labels of k's copies.
func (b CopyLabels) CopyLabels(ctx context.Context, tenantID tenant.ID, k kind.Slug) ([]string, error) {
	return b.Labels.Handle(ctx, companysettingsquery.CopyLabelsQuery{TenantID: tenantID, Kind: string(k)})
}

// DocumentLetterhead answers the documents module's sources.LetterheadReader from Identity (the
// company and its drug licences) and Company Settings (what it prints).
type DocumentLetterhead struct {
	Company  identityquery.CompanyProfileHandler
	Licences identityquery.ValidLicencesHandler
	Settings companysettingsquery.PrintSettingsHandler
}

// CompanyProfile answers the issuing company.
func (b DocumentLetterhead) CompanyProfile(ctx context.Context, tenantID tenant.ID) (documentsquery.CompanyFacts, error) {
	v, err := b.Company.Handle(ctx, identityquery.CompanyProfileQuery{TenantID: tenantID})
	if err != nil {
		return documentsquery.CompanyFacts{}, err
	}
	return documentsquery.CompanyFacts(v), nil
}

// ValidLicences answers the drug licences in force on day.
func (b DocumentLetterhead) ValidLicences(ctx context.Context, tenantID tenant.ID, day time.Time) ([]documentsquery.LicenceFacts, error) {
	views, err := b.Licences.Handle(ctx, identityquery.ValidLicencesQuery{TenantID: tenantID, Day: day})
	if err != nil {
		return nil, err
	}
	out := make([]documentsquery.LicenceFacts, 0, len(views))
	for _, v := range views {
		out = append(out, documentsquery.LicenceFacts{Forms: v.Forms, Number: v.Number, ValidTo: v.ValidTo})
	}
	return out, nil
}

// PrintSettings answers what the company prints on a document.
func (b DocumentLetterhead) PrintSettings(ctx context.Context, tenantID tenant.ID) (documentsquery.PrintFacts, error) {
	v, err := b.Settings.Handle(ctx, companysettingsquery.PrintSettingsQuery{TenantID: tenantID})
	if err != nil {
		return documentsquery.PrintFacts{}, err
	}
	f := v.Fields
	return documentsquery.PrintFacts{
		LogoFileID: f.LogoFileID, SignatureFileID: f.SignatureFileID,
		Phone: f.Phone, Email: f.Email, Website: f.Website,
		SignatoryName: f.SignatoryName, SignatoryTitle: f.SignatoryTitle,
	}, nil
}
