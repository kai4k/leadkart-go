package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// The handler acts on the mark as it stands, never on the event that reported it: a stale "on" after a lift changes nothing,
// and a lift on a listed lead leaves it listed.
func TestUnlistLeadWhileMarked_ActsOnTheMarkAsItStands(t *testing.T) {
	t.Parallel()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	rig := func(t *testing.T) (command.UnlistLeadWhileMarkedHandler, command.SetDoNotContactHandler, *platformtest.FakePlatformLeadRepository, unverifiedcontact.ID, platformlead.ID) {
		t.Helper()
		contacts := platformtest.NewFakeUnverifiedContactRepository()
		leads := platformtest.NewFakePlatformLeadRepository()
		c, err := unverifiedcontact.New(unverifiedcontact.ID(ids.NewV7().String()), formWith(t, "Marked", "+919800000051"), agent, nowFunc())
		if err != nil {
			t.Fatal(err)
		}
		lead := seedAvailableLead(t, leads)
		if err := c.StartCall(nowFunc()); err != nil {
			t.Fatal(err)
		}
		if err := c.MarkVerified(lead.String(), agent, nowFunc()); err != nil {
			t.Fatal(err)
		}
		if err := contacts.Add(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		h := command.NewUnlistLeadWhileMarkedHandler(platformtest.NewFakeUnitOfWork(contacts), contacts, command.NewUnlistLeadHandler(leads, nowFunc))
		return h, command.NewSetDoNotContactHandler(contacts, nowFunc), leads, c.ID(), lead
	}
	state := func(t *testing.T, leads *platformtest.FakePlatformLeadRepository, id platformlead.ID) platformlead.ListingState {
		t.Helper()
		l, err := leads.GetByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return l.ListingState()
	}

	t.Run("marked: unlists, and a replay is harmless", func(t *testing.T) {
		t.Parallel()
		h, set, leads, c, lead := rig(t)
		if err := set.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: c, On: true, Reason: "asked", By: agent}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := h.Handle(t.Context(), command.UnlistLeadWhileMarkedCommand{ContactID: c}); err != nil {
				t.Fatal(err)
			}
		}
		if state(t, leads, lead) != platformlead.Unlisted {
			t.Error("a marked contact's lead stayed listed")
		}
	})
	t.Run("not marked (a stale on after a lift, or a lift on a listed lead): stays listed", func(t *testing.T) {
		t.Parallel()
		h, set, leads, c, lead := rig(t)
		for _, on := range []bool{true, false} {
			if err := set.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: c, On: on, Reason: "asked", By: agent}); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.Handle(t.Context(), command.UnlistLeadWhileMarkedCommand{ContactID: c}); err != nil {
			t.Fatal(err)
		}
		if state(t, leads, lead) != platformlead.Listed {
			t.Error("a stale on unlisted a lead whose mark was lifted")
		}
	})
	t.Run("unknown contact: nothing to do", func(t *testing.T) {
		t.Parallel()
		h, _, _, _, _ := rig(t)
		if err := h.Handle(t.Context(), command.UnlistLeadWhileMarkedCommand{ContactID: unverifiedcontact.ID(ids.NewV7().String())}); err != nil {
			t.Errorf("unknown contact = %v, want nil", err)
		}
	})
}
