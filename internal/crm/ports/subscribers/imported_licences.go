package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
)

// HandlerImportedLicences is the CI-stable handler name. DO NOT rename.
const HandlerImportedLicences = "crm.subscribers.RecordImportedLicences"

// arch-test:idempotency-via-natural-key-precheck — a number the lead already holds is skipped, so a redelivery adds nothing.

// ImportedLicencesSubscriber records the drug licence numbers of imported leads (`crm.leads_imported.v1`).
type ImportedLicencesSubscriber struct {
	licences command.LeadLicences
}

// NewImportedLicencesSubscriber wires the subscriber.
func NewImportedLicencesSubscriber(licences command.LeadLicences) *ImportedLicencesSubscriber {
	return &ImportedLicencesSubscriber{licences: licences}
}

// Handle is the typed handler for `crm.leads_imported.v1`.
func (s *ImportedLicencesSubscriber) Handle(ctx context.Context, evt *integrationevents.LeadsImportedV1) error {
	ids := make([]crmlead.ID, len(evt.LeadIDs))
	for i, id := range evt.LeadIDs {
		ids[i] = crmlead.ID(id.String())
	}
	if err := s.licences.ImportFromProfiles(ctx, tenancy.ID(evt.TenantIDClaim.String()), ids); err != nil {
		return fmt.Errorf("crm subscribers: record imported licences: %w", err)
	}
	return nil
}
