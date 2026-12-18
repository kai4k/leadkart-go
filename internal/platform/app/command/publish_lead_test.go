package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// publishFixture verifies a contact (which writes the contact and enqueues the event) and gives the subscriber's handler.
func publishFixture(t *testing.T) (verifyFixture, integrationevents.ContactVerifiedV1, command.PublishLeadHandler, *platformtest.FakeOutbox) {
	t.Helper()
	f := newVerifyFixture(t, nil)
	if _, err := f.handler.Handle(t.Context(), f.cmd()); err != nil {
		t.Fatalf("verify: %v", err)
	}
	ev := verifiedEvent(t, f.outbox)
	publishOutbox := platformtest.NewFakeOutbox()
	h := command.NewPublishLeadHandler(platformtest.NewFakeUnitOfWork(f.contacts, f.leads), f.contacts, f.leads, publishOutbox, nowFunc)
	return f, ev, h, publishOutbox
}

func TestPublishLead_EmitsLeadVerified(t *testing.T) {
	t.Parallel()
	f, ev, h, out := publishFixture(t)
	if err := h.Handle(t.Context(), command.PublishLeadCommand{Event: ev}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	lead, err := f.leads.GetByID(t.Context(), platformlead.ID(ev.PlatformLeadID))
	if err != nil {
		t.Fatalf("lead not stored: %v", err)
	}
	if lead.Tier() != platformlead.TierStandard || lead.SaleLimit() != 6 || lead.CurrentPricePaisa() != 50000 || !lead.IsAvailable() {
		t.Errorf("lead tier %q limit %d price %d", lead.Tier(), lead.SaleLimit(), lead.CurrentPricePaisa())
	}
	if lead.SourceContactID() != f.contact || lead.Listing().Consent == nil || lead.Listing().Consent.AskedBy != f.agent {
		t.Errorf("lead source %q consent %+v", lead.SourceContactID(), lead.Listing().Consent)
	}
	if len(out.Events) != 1 {
		t.Fatalf("events = %d, want platform.lead_verified.v1", len(out.Events))
	}
	lv, ok := out.Events[0].(integrationevents.LeadVerifiedV1)
	if !ok || lv.PlatformLeadID != ev.PlatformLeadID || lv.LeadSnapshot.ContactName != "Test Pharma" || lv.LeadSnapshot.MobileE164 != "+919876543210" {
		t.Errorf("lead_verified = %#v", out.Events[0])
	}
}

// A redelivery of the event, or a second event for the same contact, publishes nothing twice.
func TestPublishLead_ReplayIsANoOp(t *testing.T) {
	t.Parallel()
	f, ev, h, out := publishFixture(t)
	if err := h.Handle(t.Context(), command.PublishLeadCommand{Event: ev}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := h.Handle(t.Context(), command.PublishLeadCommand{Event: ev}); err != nil {
		t.Fatalf("replay: %v, want nil", err)
	}
	if len(f.leads.Store) != 1 || len(out.Events) != 1 {
		t.Errorf("leads %d, events %d; want 1 and 1", len(f.leads.Store), len(out.Events))
	}
}

// An event of a contact that is gone (or never verified) cannot publish: the error is visible, not swallowed.
func TestPublishLead_RefusesAContactThatIsNotVerified(t *testing.T) {
	t.Parallel()
	_, ev, h, _ := publishFixture(t)
	ev.ContactID = ids.NewV7().String()
	err := h.Handle(t.Context(), command.PublishLeadCommand{Event: ev})
	if !errors.Is(err, unverifiedcontact.ErrNotFound) && !errors.Is(err, command.ErrContactNotFound) {
		t.Fatalf("err = %v, want the contact not found", err)
	}
}
