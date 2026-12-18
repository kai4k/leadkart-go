package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

func TestUnlistLead_UnlistsOnceWithItsReason(t *testing.T) {
	t.Parallel()
	leads := platformtest.NewFakePlatformLeadRepository()
	id := seedAvailableLead(t, leads)
	h := command.NewUnlistLeadHandler(leads, nowFunc)

	for i := range 2 { // the second is a replayed delivery
		if err := h.Handle(t.Context(), command.UnlistLeadCommand{LeadID: id, Reason: "do_not_contact"}); err != nil {
			t.Fatalf("unlist %d: %v", i, err)
		}
	}
	l, err := leads.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if l.ListingState() != platformlead.Unlisted || l.Listing().UnlistedReason != "do_not_contact" {
		t.Errorf("listing = %s %q, want unlisted for do_not_contact", l.ListingState(), l.Listing().UnlistedReason)
	}
}
