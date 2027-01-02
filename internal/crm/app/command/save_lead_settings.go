package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

// SaveLeadSettingsCommand is a company's lead settings as one of its members wrote them.
type SaveLeadSettingsCommand struct {
	TenantID tenancy.ID
	By       string
	Input    leadsettings.Input
}

// SaveLeadSettingsHandler writes a company's lead settings.
type SaveLeadSettingsHandler struct {
	settings leadsettings.Repository
	newID    func() string
	now      func() time.Time
}

// NewSaveLeadSettingsHandler wires the handler.
func NewSaveLeadSettingsHandler(settings leadsettings.Repository, newID func() string, now func() time.Time) SaveLeadSettingsHandler {
	if settings == nil || newID == nil || now == nil {
		panic("command: NewSaveLeadSettingsHandler all dependencies required")
	}
	return SaveLeadSettingsHandler{settings: settings, newID: newID, now: now}
}

// Handle replaces the company's settings, or writes its first.
func (h SaveLeadSettingsHandler) Handle(ctx context.Context, cmd SaveLeadSettingsCommand) error {
	now := h.now()
	replace := func(s *leadsettings.Settings) error { return s.Replace(cmd.Input, h.newID, cmd.By, now) }
	err := h.settings.UpdateByID(ctx, cmd.TenantID, replace)
	if errors.Is(err, leadsettings.ErrNotFound) {
		first, newErr := leadsettings.New(cmd.TenantID)
		if newErr != nil {
			return fmt.Errorf("save lead settings: %w", newErr)
		}
		if err := replace(first); err != nil {
			return fmt.Errorf("save lead settings: %w", err)
		}
		err = h.settings.Add(ctx, first)
		if errors.Is(err, leadsettings.ErrExists) { // a rival wrote the first set meanwhile: this one replaces it
			err = h.settings.UpdateByID(ctx, cmd.TenantID, replace)
		}
	}
	if err != nil {
		return fmt.Errorf("save lead settings: %w", err)
	}
	return nil
}
