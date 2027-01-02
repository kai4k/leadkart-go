package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

// LeadSettingsReader reads a company's lead settings.
type LeadSettingsReader interface {
	GetByTenant(ctx context.Context, tenantID tenancy.ID) (*leadsettings.Settings, error)
}

// checkCustomFields refuses a lead value for a field the company does not keep.
func checkCustomFields(ctx context.Context, settings LeadSettingsReader, tid tenancy.ID, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	s, err := settings.GetByTenant(ctx, tid)
	if errors.Is(err, leadsettings.ErrNotFound) {
		s, err = leadsettings.New(tid)
	}
	if err != nil {
		return fmt.Errorf("crm: read lead settings: %w", err)
	}
	return s.CheckValues(values)
}
