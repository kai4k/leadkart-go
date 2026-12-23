package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ----- GetTenantQuery -------------------------------------------------------

// GetTenantQuery returns the full Tenant view by ID.
// HTTP layer enforces same-tenant-or-platform gate; handler trusts the caller.
type GetTenantQuery struct {
	TenantID tenancy.ID
}

// TenantView is the wire-shape of a Tenant for read endpoints.
// Zero fields surface as JSON nulls; shape is stable regardless of which VOs are set.
type TenantView struct {
	ID          string
	Slug        string
	LegalName   string
	DisplayName string
	// AdminEmail removed in migration 20260507000008; derive admin via
	// CompanyOwner-role membership (ListUsers / GetMembership path).
	Status      string
	CreatedAt   time.Time
	ActivatedAt time.Time
	SuspendedAt time.Time

	// Statutory — Indian compliance IDs (empty until declared).
	GSTNumber string
	PANNumber string

	// AdminContact — phone + postal address (may be empty).
	AdminPhone   string
	AdminAddress AdminAddressView

	// Settings — operational policy.
	PasswordPolicy PasswordPolicyView

	// DisplayPreferences — UI presentation.
	Locale     string
	TimeZone   string
	DateFormat string
	Currency   string

	// Version counts the section edits that changed the company (C5-1); a section PATCH sends it back
	// as expected_version.
	Version int64

	// MissingFields is the company's own gaps (completeness field codes: tenant), in order; computed.
	MissingFields []string
}

// AdminAddressView is the postal-address projection in TenantView.
type AdminAddressView struct {
	Street    string
	City      string
	District  string
	State     string
	StateCode string
	Pincode   string
}

// PasswordPolicyView is the password-policy slice of TenantView.
type PasswordPolicyView struct {
	MinLength         int
	RequireUppercase  bool
	RequireLowercase  bool
	RequireDigit      bool
	RequireSymbol     bool
	MaxFailedAttempts int
	LockoutMinutes    int
}

// GetTenantHandler runs the read.
type GetTenantHandler struct {
	licences LicenceReadModel
	now      func() time.Time
	tenants  CompanyReader
}

// NewGetTenantHandler wires the handler.
func NewGetTenantHandler(tenants CompanyReader, licences LicenceReadModel, now func() time.Time) GetTenantHandler {
	if tenants == nil || licences == nil || now == nil {
		panic("query: NewGetTenantHandler tenants, licences and now required")
	}
	return GetTenantHandler{tenants: tenants, licences: licences, now: now}
}

// Handle returns the TenantView or [tenant.ErrNotFound] when the ID
// has no corresponding row.
func (h GetTenantHandler) Handle(ctx context.Context, q GetTenantQuery) (TenantView, error) {
	if q.TenantID.IsZero() {
		return TenantView{}, errors.New("get_tenant: tenant id required")
	}
	t, err := h.tenants.GetByID(ctx, q.TenantID)
	if err != nil {
		return TenantView{}, fmt.Errorf("get_tenant: %w", err)
	}
	licensed, err := hasValidLicence(ctx, h.licences, t.ID(), h.now())
	if err != nil {
		return TenantView{}, fmt.Errorf("get_tenant: %w", err)
	}
	return projectTenant(t, licensed), nil
}

// ----- GetTenantBySlugQuery -------------------------------------------------

// GetTenantBySlugQuery returns the full Tenant view by slug.
// Authz is the caller's responsibility (ADR 0044 enumeration safety):
// HTTP layer emits 404 (not 403) on tenant-ID mismatch so guessable
// slugs don't leak existence. Handler is scope-agnostic.
type GetTenantBySlugQuery struct {
	Slug slug.Slug
}

// GetTenantBySlugHandler runs the slug read. Returns
// [tenant.ErrNotFound] when no row matches.
type GetTenantBySlugHandler struct {
	licences LicenceReadModel
	now      func() time.Time
	tenants  CompanyBySlugReader
}

// NewGetTenantBySlugHandler wires the handler.
func NewGetTenantBySlugHandler(tenants CompanyBySlugReader, licences LicenceReadModel, now func() time.Time) GetTenantBySlugHandler {
	if tenants == nil || licences == nil || now == nil {
		panic("query: NewGetTenantBySlugHandler tenants, licences and now required")
	}
	return GetTenantBySlugHandler{tenants: tenants, licences: licences, now: now}
}

// Handle returns the TenantView for the slug or [tenant.ErrNotFound].
// Defends against an empty slug (belt-and-braces; HTTP boundary validates first).
func (h GetTenantBySlugHandler) Handle(ctx context.Context, q GetTenantBySlugQuery) (TenantView, error) {
	if q.Slug.String() == "" {
		return TenantView{}, errors.New("get_tenant_by_slug: slug required")
	}
	t, err := h.tenants.GetBySlug(ctx, q.Slug)
	if err != nil {
		return TenantView{}, fmt.Errorf("get_tenant_by_slug: %w", err)
	}
	licensed, err := hasValidLicence(ctx, h.licences, t.ID(), h.now())
	if err != nil {
		return TenantView{}, fmt.Errorf("get_tenant_by_slug: %w", err)
	}
	return projectTenant(t, licensed), nil
}

func projectTenant(t *tenant.Tenant, hasLicence bool) TenantView {
	statutory := t.Statutory()
	contact := t.AdminContact()
	policy := t.Settings().EffectivePasswordPolicy() // a tenant with no stored policy has the default
	prefs := t.DisplayPreferences()
	addr := contact.Address()

	return TenantView{
		ID:          t.ID().String(),
		Slug:        t.Slug().String(),
		LegalName:   t.LegalName(),
		DisplayName: t.DisplayName(),
		Status:      t.Status().String(),
		CreatedAt:   t.CreatedAt().UTC(),
		ActivatedAt: t.ActivatedAt().UTC(),
		SuspendedAt: t.SuspendedAt().UTC(),

		GSTNumber: statutory.GST().String(),
		PANNumber: statutory.PAN().String(),

		AdminPhone: contact.Phone().String(),
		AdminAddress: AdminAddressView{
			Street:    addr.Street(),
			City:      addr.City(),
			District:  addr.District(),
			State:     addr.State(),
			StateCode: addr.StateCode(),
			Pincode:   addr.Pincode(),
		},

		PasswordPolicy: PasswordPolicyView{
			MinLength:         policy.MinLength(),
			RequireUppercase:  policy.RequireUppercase(),
			RequireLowercase:  policy.RequireLowercase(),
			RequireDigit:      policy.RequireDigit(),
			RequireSymbol:     policy.RequireSymbol(),
			MaxFailedAttempts: policy.MaxFailedAttempts(),
			LockoutMinutes:    policy.LockoutMinutes(),
		},

		Locale:     prefs.Locale(),
		TimeZone:   prefs.TimeZone(),
		DateFormat: prefs.DateFormat(),
		Currency:   prefs.Currency(),
		Version:    t.Version(),

		MissingFields: completeness.Fields(t.MissingFields(hasLicence)),
	}
}
