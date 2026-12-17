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

// dncRig is a verified contact and its listed lead, with the subscriber wired over fakes.
type dncRig struct {
	handler  *subscribers.UnlistLeadOnDoNotContact
	leads    *platformtest.FakePlatformLeadRepository
	contacts *platformtest.FakeUnverifiedContactRepository
	contact  unverifiedcontact.ID
	lead     platformlead.ID
	agent    unverifiedcontact.MembershipID
}

func newDNCRig(t *testing.T, withLead bool) dncRig {
	t.Helper()
	r := dncRig{
		leads: platformtest.NewFakePlatformLeadRepository(), contacts: platformtest.NewFakeUnverifiedContactRepository(),
		contact: unverifiedcontact.ID(ids.NewV7().String()), lead: platformlead.ID(ids.NewV7().String()),
		agent: unverifiedcontact.MembershipID(ids.NewV7().String()),
	}
	c, err := unverifiedcontact.New(r.contact, dncForm(t), r.agent, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if withLead {
		if err := c.StartCall(testNow); err != nil {
			t.Fatal(err)
		}
		if err := c.MarkVerified(r.lead.String(), r.agent, testNow); err != nil {
			t.Fatal(err)
		}
		l, err := platformlead.NewFromUnverifiedContact(r.lead, r.contact, dncForm(t), r.agent, platformleadtest.Publish(), testNow)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.leads.Add(t.Context(), l); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.contacts.Add(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	unlist := command.NewUnlistLeadHandler(r.leads, func() time.Time { return testNow })
	r.handler = subscribers.NewUnlistLeadOnDoNotContact(command.NewUnlistLeadWhileMarkedHandler(platformtest.NewFakeUnitOfWork(), r.contacts, unlist))
	return r
}

// mark turns the contact's mark on or off, as staff do, and answers the event that reports it.
func (r dncRig) mark(t *testing.T, on bool) *platformevents.ContactDoNotContactSetV1 {
	t.Helper()
	if err := command.NewSetDoNotContactHandler(r.contacts, func() time.Time { return testNow }).Handle(t.Context(), command.SetDoNotContactCommand{
		ContactID: r.contact, On: on, Reason: "x", By: r.agent,
	}); err != nil {
		t.Fatal(err)
	}
	return &platformevents.ContactDoNotContactSetV1{ContactID: r.contact.String(), PlatformLeadID: r.lead.String(), On: on, Reason: "x", ByMembershipID: r.agent.String(), OccurredAtUTC: testNow}
}

func (r dncRig) state(t *testing.T) platformlead.ListingState {
	t.Helper()
	l, err := r.leads.GetByID(t.Context(), r.lead)
	if err != nil {
		t.Fatal(err)
	}
	return l.ListingState()
}

func TestUnlistLeadOnDoNotContact_OnlyWhenSetAndOnALead(t *testing.T) {
	t.Parallel()

	t.Run("set unlists the lead", func(t *testing.T) {
		t.Parallel()
		r := newDNCRig(t, true)
		if err := r.handler.Handle(t.Context(), r.mark(t, true)); err != nil {
			t.Fatal(err)
		}
		if r.state(t) != platformlead.Unlisted {
			t.Error("lead still listed")
		}
	})
	t.Run("lifting the mark on a listed lead leaves it listed", func(t *testing.T) {
		t.Parallel()
		r := newDNCRig(t, true)
		r.mark(t, true) // the mark was on; its event is not what this case delivers
		if err := r.handler.Handle(t.Context(), r.mark(t, false)); err != nil {
			t.Fatal(err)
		}
		if r.state(t) != platformlead.Listed {
			t.Error("the lift unlisted a listed lead")
		}
	})
	t.Run("lifting does not list it again", func(t *testing.T) {
		t.Parallel()
		r := newDNCRig(t, true)
		if err := r.handler.Handle(t.Context(), r.mark(t, true)); err != nil {
			t.Fatal(err)
		}
		if err := r.handler.Handle(t.Context(), r.mark(t, false)); err != nil {
			t.Fatal(err)
		}
		if r.state(t) != platformlead.Unlisted {
			t.Error("lifting the mark listed the lead again")
		}
	})
	t.Run("a contact without a lead has nothing to unlist", func(t *testing.T) {
		t.Parallel()
		r := newDNCRig(t, false)
		if err := r.handler.Handle(t.Context(), r.mark(t, true)); err != nil {
			t.Errorf("no lead: %v", err)
		}
	})
	t.Run("an unknown contact is not an error", func(t *testing.T) {
		t.Parallel()
		r := newDNCRig(t, true)
		e := r.mark(t, true)
		e.ContactID = ids.NewV7().String()
		if err := r.handler.Handle(t.Context(), e); err != nil {
			t.Errorf("unknown contact: %v", err)
		}
		if r.state(t) != platformlead.Listed {
			t.Error("a foreign event unlisted a lead")
		}
	})
}

// A mark event can arrive late or twice. What it reports is a past mark, so it acts on the contact's mark as it stands now: a
// lift between the mark and the replayed "on" leaves the lead alone, and so does a person's relist after the lift.
func TestUnlistLeadOnDoNotContact_AStaleOnEventDoesNothing(t *testing.T) {
	t.Parallel()

	t.Run("the mark was lifted before the first delivery", func(t *testing.T) {
		t.Parallel()
		r := newDNCRig(t, true)
		on := r.mark(t, true)
		r.mark(t, false)
		if err := r.handler.Handle(t.Context(), on); err != nil {
			t.Fatal(err)
		}
		if r.state(t) != platformlead.Listed {
			t.Error("a stale on-event unlisted a lead whose mark is off")
		}
	})
	t.Run("a person relisted the lead after the lift, then the old event is replayed", func(t *testing.T) {
		t.Parallel()
		r := newDNCRig(t, true)
		on := r.mark(t, true)
		if err := r.handler.Handle(t.Context(), on); err != nil {
			t.Fatal(err)
		}
		r.mark(t, false)
		if err := r.leads.UpdateByID(t.Context(), r.lead, func(l *platformlead.PlatformLead) (bool, error) {
			l.Relist(testNow)
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := r.handler.Handle(t.Context(), on); err != nil {
			t.Fatal(err)
		}
		if r.state(t) != platformlead.Listed {
			t.Error("a replayed on-event unlisted a relisted lead whose mark is off")
		}
	})
	t.Run("a replay while the mark is still on changes nothing more", func(t *testing.T) {
		t.Parallel()
		r := newDNCRig(t, true)
		on := r.mark(t, true)
		for range 2 {
			if err := r.handler.Handle(t.Context(), on); err != nil {
				t.Fatal(err)
			}
		}
		if r.state(t) != platformlead.Unlisted {
			t.Error("the lead is listed while the mark is on")
		}
	})
}

func TestHandlers_TheUnlistStepIsReplaySafe(t *testing.T) {
	t.Parallel()
	got := messaging.ReplaySafeHandlerNames(subscribers.Handlers(nil, nil, nil, subscribers.NewUnlistLeadOnDoNotContact(command.UnlistLeadWhileMarkedHandler{})))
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
