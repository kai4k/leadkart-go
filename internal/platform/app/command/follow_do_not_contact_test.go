package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// The leads of a number follow its mark by version: every lead of the number, each in its own update, and no other number's.
func TestFollowDoNotContact_EveryLeadOfTheNumberAppliesNewerVersionsOnly(t *testing.T) {
	t.Parallel()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	const mobile, otherMobile = "+919800000081", "+919800000082"
	leads := platformtest.NewFakePlatformLeadRepository()
	add := func(mobile string) platformlead.ID {
		t.Helper()
		id := platformlead.ID(ids.NewV7().String())
		l, err := platformlead.NewFromUnverifiedContact(id, unverifiedcontact.ID(ids.NewV7().String()), formWith(t, "Lead", mobile), agent, platformleadtest.Publish(), nowFunc())
		if err != nil {
			t.Fatal(err)
		}
		if err := leads.Add(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, twin, other := add(mobile), add(mobile), add(otherMobile)
	h := command.NewFollowDoNotContactHandler(leads, leads, nowFunc)
	state := func(id platformlead.ID) platformlead.ListingState {
		t.Helper()
		l, err := leads.GetByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return l.ListingState()
	}
	follow := func(version int64, on bool) {
		t.Helper()
		if err := h.Handle(t.Context(), command.FollowDoNotContactCommand{Mobile: mobile, Version: version, On: on}); err != nil {
			t.Fatal(err)
		}
	}

	follow(2, false) // the lift (v2) arrives before the mark (v1)
	follow(1, true)  // the stale mark: older than what each lead applied
	if state(first) != platformlead.Listed || state(twin) != platformlead.Listed {
		t.Fatal("a stale on after a newer off unlisted a lead")
	}
	follow(3, true)
	if state(first) != platformlead.Unlisted || state(twin) != platformlead.Unlisted {
		t.Error("the newest change (a mark) left a lead of the number listed")
	}
	if state(other) != platformlead.Listed {
		t.Error("the mark of one number unlisted a lead of another")
	}
	follow(3, true) // a replay
	follow(4, false)
	if state(first) != platformlead.Unlisted {
		t.Error("a lift listed a lead again: only a person relists")
	}
	if err := h.Handle(t.Context(), command.FollowDoNotContactCommand{Mobile: "+919800000099", Version: 1, On: true}); err != nil {
		t.Errorf("a number with no lead = %v, want nothing to do", err)
	}
}
