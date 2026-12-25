package subscribers_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

const dncMobile = "+919876543210"

// dncRig is a verified contact and its listed lead, with the subscriber wired over fakes. The marks are made as staff make them
// (the handler writes the register), and the events the subscriber receives are the register's own, in the order it records them.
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
	c, err := unverifiedcontact.New(r.contact, dncForm(t, dncMobile), r.agent, testNow)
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
		r.addLead(t, r.lead, dncMobile)
	}
	if err := r.contacts.Add(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	r.handler = subscribers.NewUnlistLeadOnDoNotContact(command.NewFollowDoNotContactHandler(r.leads, r.leads, func() time.Time { return testNow }))
	return r
}

func (r dncRig) addLead(t *testing.T, id platformlead.ID, mobile string) {
	t.Helper()
	source := r.contact // a contact publishes one lead (uq_pl_source_contact): a second lead of the number comes from another contact
	if id != r.lead {
		source = unverifiedcontact.ID(ids.NewV7().String())
	}
	l, err := platformlead.NewFromUnverifiedContact(id, source, dncForm(t, mobile), r.agent, platformleadtest.Publish(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.leads.Add(t.Context(), l); err != nil {
		t.Fatal(err)
	}
}

// mark turns the number's mark on or off, as staff do, and answers the event that reports that change.
func (r dncRig) mark(t *testing.T, on bool) *platformevents.ContactDoNotContactSetV1 {
	t.Helper()
	register := r.contacts.Numbers
	before := len(register.DrainedEvents)
	err := command.NewSetDoNotContactHandler(platformtest.NewFakeUnitOfWork(r.contacts), r.contacts, register, func() time.Time { return testNow }).
		Handle(t.Context(), command.SetDoNotContactCommand{ContactID: r.contact, On: on, Reason: "x", By: r.agent})
	if err != nil {
		t.Fatal(err)
	}
	if len(register.DrainedEvents) != before+1 {
		t.Fatalf("the mark recorded %d events, want 1", len(register.DrainedEvents)-before)
	}
	e := register.DrainedEvents[before].(donotcontact.ChangedEvent)
	return &platformevents.ContactDoNotContactSetV1{
		ContactID: e.ViaContactID.String(), MobileE164: e.Mobile, Version: e.Version, On: e.On, Reason: e.Reason, ByMembershipID: e.By.String(), OccurredAtUTC: e.At,
	}
}

func (r dncRig) state(t *testing.T) platformlead.ListingState {
	t.Helper()
	return r.stateOf(t, r.lead)
}

func (r dncRig) stateOf(t *testing.T, id platformlead.ID) platformlead.ListingState {
	t.Helper()
	l, err := r.leads.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return l.ListingState()
}

func (r dncRig) deliver(t *testing.T, events ...*platformevents.ContactDoNotContactSetV1) {
	t.Helper()
	for _, e := range events {
		if err := r.handler.Handle(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
}

// The subscriber hands the command the event's number, state and version; the follow rules are proven in app/command and domain.
func TestUnlistLeadOnDoNotContact_MapsTheEvent(t *testing.T) {
	t.Parallel()

	r := newDNCRig(t, true)
	on := r.mark(t, true)
	r.deliver(t, r.mark(t, false), on) // the newer lift first: the older mark is stale by its version
	if r.state(t) != platformlead.Listed {
		t.Error("a stale on-event unlisted a lead whose newer change was a lift")
	}
	r.deliver(t, r.mark(t, true))
	if r.state(t) != platformlead.Unlisted {
		t.Error("lead still listed")
	}
}

func TestHandlers_TheUnlistStepIsReplaySafe(t *testing.T) {
	t.Parallel()
	got := messaging.ReplaySafeHandlerNames(subscribers.Handlers(nil, nil, nil, subscribers.NewUnlistLeadOnDoNotContact(command.FollowDoNotContactHandler{})))
	if len(got) != 1 || got[0] != subscribers.HandlerUnlistLeadOnDoNotContact {
		t.Errorf("replay-safe = %v, want only the unlist step", got)
	}
}

func dncForm(t *testing.T, mobile string) leadform.Form {
	t.Helper()
	f, err := leadform.New(leadform.Input{
		ContactName: "Test Pharma", MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: leadform.BusinessTypePCD, MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue: leadform.OrderValueUpto25000, BuyTimeline: leadform.BuyTimelineWithin15Days,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}
