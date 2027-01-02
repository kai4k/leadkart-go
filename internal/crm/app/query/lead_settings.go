package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

// CustomFieldView is a field the company keeps on its leads.
type CustomFieldView struct {
	ID     string
	Label  string
	Active bool
}

// LeadSettingsView is a company's lead settings; version 0 is the defaults, never saved. An empty WebFormKey is a form that is off.
type LeadSettingsView struct {
	MatureAfterDays int
	WebFormKey      string
	WebFormTitle    string
	CustomFields    []CustomFieldView
	Version         int
	UpdatedAt       time.Time
	UpdatedBy       string
}

// LeadSettingsLoader loads a company's settings.
type LeadSettingsLoader interface {
	GetByTenant(ctx context.Context, tenantID tenancy.ID) (*leadsettings.Settings, error)
}

// GetLeadSettingsHandler reads a company's lead settings.
type GetLeadSettingsHandler struct{ settings LeadSettingsLoader }

// NewGetLeadSettingsHandler wires the handler.
func NewGetLeadSettingsHandler(settings LeadSettingsLoader) GetLeadSettingsHandler {
	if settings == nil {
		panic("query: NewGetLeadSettingsHandler settings required")
	}
	return GetLeadSettingsHandler{settings: settings}
}

// Handle answers the settings.
func (h GetLeadSettingsHandler) Handle(ctx context.Context, tid tenancy.ID) (LeadSettingsView, error) {
	s, err := h.settings.GetByTenant(ctx, tid)
	if errors.Is(err, leadsettings.ErrNotFound) {
		s, err = leadsettings.New(tid)
	}
	if err != nil {
		return LeadSettingsView{}, fmt.Errorf("get lead settings: %w", err)
	}
	fields := []CustomFieldView{}
	for _, f := range s.CustomFields() {
		fields = append(fields, CustomFieldView(f))
	}
	return LeadSettingsView{
		MatureAfterDays: s.MatureAfterDays(), WebFormKey: s.WebFormKey(), WebFormTitle: s.WebFormTitle(),
		CustomFields: fields, Version: s.Version(), UpdatedAt: s.UpdatedAt(), UpdatedBy: s.UpdatedByMembershipID(),
	}, nil
}
