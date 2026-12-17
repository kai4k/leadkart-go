package subscribers_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

func TestUnlistLeadOnDoNotContact_OnlyWhenSetAndOnALead(t *testing.T) {
	t.Parallel()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	build := func(t *testing.T) (*subscribers.UnlistLeadOnDoNotContact, *platformtest.FakePlatformLeadRepository, platformlead.ID) {
		t.Helper()
		leads := platformtest.NewFakePlatformLeadRepository()
		id := platformlead.ID(ids.NewV7().String())
		l, err := platformlead.NewFromUnverifiedContact(id, unverifiedcontact.ID(ids.NewV7().String()), dncForm(t), agent, platformleadtest.Publish(), testNow)
		if err != nil {
			t.Fatal(err)
		}
		if err := leads.Add(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		return subscribers.NewUnlistLeadOnDoNotContact(command.NewUnlistLeadHandler(leads, func() time.Time { return testNow })), leads, id
	}
	evt := func(id platformlead.ID, on bool) *platformevents.ContactDoNotContactSetV1 {
		return &platformevents.ContactDoNotContactSetV1{ContactID: ids.NewV7().String(), PlatformLeadID: id.String(), On: on, Reason: "x", ByMembershipID: agent.String(), OccurredAtUTC: testNow}
	}

	t.Run("set unlists the lead", func(t *testing.T) {
		t.Parallel()
		h, leads, id := build(t)
		if err := h.Handle(t.Context(), evt(id, true)); err != nil {
			t.Fatal(err)
		}
		if l, _ := leads.GetByID(t.Context(), id); l.ListingState() != platformlead.Unlisted {
			t.Error("lead still listed")
		}
	})
	t.Run("lifting does not list it again", func(t *testing.T) {
		t.Parallel()
		h, leads, id := build(t)
		if err := h.Handle(t.Context(), evt(id, true)); err != nil {
			t.Fatal(err)
		}
		if err := h.Handle(t.Context(), evt(id, false)); err != nil {
			t.Fatal(err)
		}
		if l, _ := leads.GetByID(t.Context(), id); l.ListingState() != platformlead.Unlisted {
			t.Error("lifting the mark listed the lead again")
		}
	})
	t.Run("a contact without a lead has nothing to unlist", func(t *testing.T) {
		t.Parallel()
		h, _, _ := build(t)
		e := evt("", true)
		e.PlatformLeadID = ""
		if err := h.Handle(t.Context(), e); err != nil {
			t.Errorf("no lead: %v", err)
		}
	})
}

func TestHandlers_TheUnlistStepIsReplaySafe(t *testing.T) {
	t.Parallel()
	got := messaging.ReplaySafeHandlerNames(subscribers.Handlers(nil, nil, nil, subscribers.NewUnlistLeadOnDoNotContact(command.UnlistLeadHandler{})))
	if len(got) != 1 || got[0] != subscribers.HandlerUnlistLeadOnDoNotContact {
		t.Errorf("replay-safe = %v, want only the unlist step", got)
	}
}

func dncForm(t *testing.T) leadform.Form {
	t.Helper()
	f, err := leadform.New(leadform.Input{
		ContactName: "Test Pharma", MobileE164: "+919876543210", Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: leadform.BusinessTypePCD, MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue: leadform.OrderValueUpto25000, BuyTimeline: leadform.BuyTimelineWithin15Days,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}
