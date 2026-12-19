package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LicenceReadModel reads drug licences: a company's own (at most [companylicence.MaxPerCompany]), and which
// companies hold an active licence in force on a day.
type LicenceReadModel interface {
	ListByTenant(ctx context.Context, tenantID tenant.ID) ([]*companylicence.Licence, error)
	LicensedCompanies(ctx context.Context, tenantIDs []tenant.ID, day time.Time) (map[tenant.ID]bool, error)
}

// The status of a licence on the day it is read.
const (
	LicenceActive   = "active"
	LicenceExpired  = "expired"
	LicenceInactive = "inactive"
)

// LicenceView is one licence as a read shows it.
type LicenceView struct {
	ID               string
	Forms            []string
	Number           string
	IssuingStateCode string
	ValidFrom        string // YYYY-MM-DD
	ValidTo          string // YYYY-MM-DD; "" when it has no end
	Active           bool
	Status           string
	Version          int64
}

// CompanyLicencesQuery asks for every licence a company keeps.
type CompanyLicencesQuery struct{ TenantID tenant.ID }

// CompanyLicencesHandler lists a company's licences.
type CompanyLicencesHandler struct {
	licences LicenceReadModel
	now      func() time.Time
}

// NewCompanyLicencesHandler wires the handler.
func NewCompanyLicencesHandler(licences LicenceReadModel, now func() time.Time) CompanyLicencesHandler {
	if licences == nil || now == nil {
		panic("query: NewCompanyLicencesHandler licences and now required")
	}
	return CompanyLicencesHandler{licences: licences, now: now}
}

// Handle answers the company's licences, oldest first.
func (h CompanyLicencesHandler) Handle(ctx context.Context, q CompanyLicencesQuery) ([]LicenceView, error) {
	licences, err := readLicences(ctx, h.licences, q.TenantID)
	if err != nil {
		return nil, fmt.Errorf("company_licences: %w", err)
	}
	today := companylicence.BusinessDay(h.now())
	views := make([]LicenceView, len(licences))
	for i, l := range licences {
		views[i] = projectLicence(l, today)
	}
	return views, nil
}

// ValidLicencesQuery asks which licences are in force on Day (a date-only value).
type ValidLicencesQuery struct {
	TenantID tenant.ID
	Day      time.Time
}

// ValidLicencesHandler is the read other modules print and check licences from.
type ValidLicencesHandler struct{ licences LicenceReadModel }

// NewValidLicencesHandler wires the handler.
func NewValidLicencesHandler(licences LicenceReadModel) ValidLicencesHandler {
	if licences == nil {
		panic("query: NewValidLicencesHandler licences required")
	}
	return ValidLicencesHandler{licences: licences}
}

// Handle answers the active licences in force on the day, oldest first.
func (h ValidLicencesHandler) Handle(ctx context.Context, q ValidLicencesQuery) ([]LicenceView, error) {
	if q.Day.IsZero() {
		return nil, errors.New("valid_licences: day required")
	}
	licences, err := readLicences(ctx, h.licences, q.TenantID)
	if err != nil {
		return nil, fmt.Errorf("valid_licences: %w", err)
	}
	var views []LicenceView
	for _, l := range licences {
		if l.ValidOn(q.Day) {
			views = append(views, projectLicence(l, q.Day))
		}
	}
	return views, nil
}

func readLicences(ctx context.Context, m LicenceReadModel, tid tenant.ID) ([]*companylicence.Licence, error) {
	if tid.IsZero() {
		return nil, errors.New("tenant id required")
	}
	return m.ListByTenant(ctx, tid)
}

// hasValidLicence reports whether the company has a licence in force on the business day of now.
func hasValidLicence(ctx context.Context, m LicenceReadModel, tid tenant.ID, now time.Time) (bool, error) {
	licences, err := readLicences(ctx, m, tid)
	if err != nil {
		return false, err
	}
	today := companylicence.BusinessDay(now)
	return slices.ContainsFunc(licences, func(l *companylicence.Licence) bool { return l.ValidOn(today) }), nil
}

func projectLicence(l *companylicence.Licence, today time.Time) LicenceView {
	forms := l.Forms()
	v := LicenceView{
		ID:               l.ID().String(),
		Forms:            make([]string, len(forms)),
		Number:           l.Number().String(),
		IssuingStateCode: l.IssuingStateCode(),
		ValidFrom:        l.Validity().ValidFrom.Format(time.DateOnly),
		Active:           l.Active(),
		Status:           LicenceActive,
		Version:          l.Version(),
	}
	for i, f := range forms {
		v.Forms[i] = string(f)
	}
	if to := l.Validity().ValidTo; to != nil {
		v.ValidTo = to.Format(time.DateOnly)
	}
	switch {
	case !l.Active():
		v.Status = LicenceInactive
	case v.ValidTo != "" && today.After(*l.Validity().ValidTo):
		v.Status = LicenceExpired
	}
	return v
}
