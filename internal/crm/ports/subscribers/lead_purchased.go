package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// HandlerName constants — CI-stable per messaging.md "stable handler
// names". Changing one of these makes every previously-processed
// message "fresh" against the inbox dedup table.
const (
	HandlerIngestLeadPurchased = "crm.subscribers.IngestLeadPurchased"
)

// arch-test:idempotency-via-natural-key-precheck — dedup happens one call-frame down: command.IngestPurchasedLeadHandler.Handle runs GetBySourcePurchaseID(PurchaseID) inside the same tx and short-circuits with AlreadyExisted=true on replay (ADR 0060). The handler returns nil on that branch so Watermill ACKs the duplicate.

// PurchasedLeadIngestor is the CRM-side subscriber that turns
// `platform.lead-purchased.v1` envelopes into CrmLead aggregates via
// the [command.IngestPurchasedLeadHandler] command. Idempotent — the
// natural-key (PurchaseID) check in the command dedups across broker
// replays + cold rebuilds.
//
// Failure modes (Watermill canon — must-succeed):
//   - JSON decode failure → return error → Watermill retries (a
//     malformed payload is a producer-side bug; the inbox dedup means
//     the retry won't double-spend the row).
//   - Command failure → return error → retry.
//   - Topic mismatch (handler wired against wrong event type) →
//     short-circuit silently per the established subscriber pattern.
type PurchasedLeadIngestor struct {
	cmd command.IngestPurchasedLeadHandler
}

// NewPurchasedLeadIngestor wires the subscriber.
func NewPurchasedLeadIngestor(cmd command.IngestPurchasedLeadHandler) *PurchasedLeadIngestor {
	return &PurchasedLeadIngestor{cmd: cmd}
}

// Handle decodes the envelope + dispatches to the command handler.
// Returns nil on duplicate (the command's AlreadyExisted result short-
// circuits without error) — Watermill ACKs the message.
func (h *PurchasedLeadIngestor) Handle(ctx context.Context, evt *platformevents.LeadPurchasedV1) error {
	_, err := h.cmd.Handle(ctx, command.IngestPurchasedLeadCommand{
		PurchaseID:              evt.PurchaseID,
		TenantID:                tenant.ID(evt.TenantIDClaim.String()),
		PlatformLeadID:          evt.PlatformLeadID,
		PurchasedByMembershipID: evt.PurchasedByMembershipID,
		AssignToMembershipID:    evt.AssignToMembershipID,
		Snapshot:                snapshotFromV1(*evt),
	})
	if err != nil {
		// retry — command-side failure (DB hiccup / lock contention); the
		// natural-key (PurchaseID) idempotency check makes the retry safe.
		return fmt.Errorf("crm subscribers: ingest: %w", err)
	}
	return nil
}

// snapshotFromV1 converts the wire payload into the domain factory's
// [crmlead.PurchaseSnapshot] shape. Just field-by-field copy; the
// domain factory does the validation.
func snapshotFromV1(evt platformevents.LeadPurchasedV1) crmlead.PurchaseSnapshot {
	s := evt.LeadSnapshot
	return crmlead.PurchaseSnapshot{
		PurchaseID:              evt.PurchaseID,
		PlatformLeadID:          evt.PlatformLeadID,
		PurchasedByMembershipID: evt.PurchasedByMembershipID,
		ContactName:             s.ContactName,
		MobileE164:              s.MobileE164,
		Email:                   s.Email,
		PinCode:                 s.PinCode,
		City:                    s.City,
		District:                s.District,
		State:                   s.State,
		Street:                  s.Street,
		HasDrugLicence:          s.HasDrugLicence,
		HasGst:                  s.HasGst,
		GstNumber:               s.GstNumber,
		HasPan:                  s.HasPan,
		PanNumber:               s.PanNumber,
		BusinessType:            s.BusinessType,
		MedicineSystem:          s.MedicineSystem,
		ProductRanges:           s.ProductRanges,
		DosageForms:             s.DosageForms,
		OrderValue:              s.OrderValue,
		BuyTimeline:             s.BuyTimeline,
	}
}
