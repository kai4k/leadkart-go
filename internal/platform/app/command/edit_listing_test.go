package command_test

import (
	"context"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func staffEditor(leads *platformtest.FakePlatformLeadRepository) command.EditListingHandler {
	return command.NewEditListingHandler(leads, platformtest.NewFakeTierReader(), nowFunc)
}

// A sale limit under the slots already held is refused with the limit's own error, and nothing changes.
func TestEditListing_LimitBelowBuyersRefused(t *testing.T) {
	t.Parallel()
	leads := platformtest.NewFakePlatformLeadRepository()
	id := seedAvailableLead(t, leads)
	require.NoError(t, leads.UpdateByID(t.Context(), id, func(l *platformlead.PlatformLead) (bool, error) {
		for i := range 3 {
			if err := platformleadtest.Buy(l, ids.NewV7().String(), platformlead.TenantID(ids.NewV7().String()), unverifiedcontact.MembershipID(ids.NewV7().String()), int64(i), nowFunc()); err != nil {
				return false, err
			}
		}
		return true, nil
	}))
	two := 2
	err := staffEditor(leads).Handle(t.Context(), command.EditListingCommand{LeadID: id, SaleLimit: &two, Reason: "too many"})
	require.ErrorIs(t, err, platformlead.ErrLimitBelowBuyers)
	l, _ := leads.GetByID(t.Context(), id)
	require.Equal(t, 6, l.SaleLimit(), "the limit did not move")

	three := 3
	require.NoError(t, staffEditor(leads).Handle(t.Context(), command.EditListingCommand{LeadID: id, SaleLimit: &three, Reason: "exactly the buyers"}))
}

// A new tier takes the tier's base price and, without a limit of its own, its default limit; the price override is cleared by null
// and left alone by absence.
func TestEditListing_TierPriceAndNote(t *testing.T) {
	t.Parallel()
	leads := platformtest.NewFakePlatformLeadRepository()
	id := seedAvailableLead(t, leads)
	tiers := platformtest.NewFakeTierReader()
	tiers.Cfg = platformlead.TierConfig{Code: platformlead.TierPremium, DefaultSaleLimit: 2, BasePricePaisa: 200000}
	h := command.NewEditListingHandler(leads, tiers, nowFunc)
	premium, price, note := platformlead.TierPremium, int64(150000), "  fresh lead  "
	require.NoError(t, h.Handle(t.Context(), command.EditListingCommand{
		LeadID: id, Tier: &premium, SetPriceOverride: true, PriceOverridePaisa: &price, PublicNote: &note, Reason: "upgrade",
	}))
	l, _ := leads.GetByID(t.Context(), id)
	require.Equal(t, platformlead.TierPremium, l.Tier())
	require.Equal(t, 2, l.SaleLimit())
	require.Equal(t, int64(150000), l.CurrentPricePaisa(), "the override rules the price")
	require.Equal(t, "fresh lead", l.Listing().PublicNote)

	gst := true
	require.NoError(t, h.Handle(t.Context(), command.EditListingCommand{LeadID: id, GstVerified: &gst, Reason: "checked"}))
	l, _ = leads.GetByID(t.Context(), id)
	require.NotNil(t, l.Listing().PriceOverridePaisa, "absent leaves the override")
	require.True(t, l.GstVerified())

	require.NoError(t, h.Handle(t.Context(), command.EditListingCommand{LeadID: id, SetPriceOverride: true, Reason: "back to the tier's price"}))
	l, _ = leads.GetByID(t.Context(), id)
	require.Nil(t, l.Listing().PriceOverridePaisa, "null clears it")
	require.Equal(t, int64(200000), l.CurrentPricePaisa())
}

func TestEditListing_RefusalsNameTheirField(t *testing.T) {
	t.Parallel()
	leads := platformtest.NewFakePlatformLeadRepository()
	id := seedAvailableLead(t, leads)
	zero, neg := 0, int64(-1)
	for name, tc := range map[string]struct {
		cmd         command.EditListingCommand
		field, code string
	}{
		"no reason":  {command.EditListingCommand{LeadID: id}, "reason", "required"},
		"zero limit": {command.EditListingCommand{LeadID: id, SaleLimit: &zero, Reason: "x"}, "sale_limit", "invalid_sale_limit"},
		"neg price":  {command.EditListingCommand{LeadID: id, SetPriceOverride: true, PriceOverridePaisa: &neg, Reason: "x"}, "price_override_paisa", "invalid_price"},
	} {
		err := staffEditor(leads).Handle(t.Context(), tc.cmd)
		fe, ok := fieldcheck.Of(err)
		require.True(t, ok, "%s: %v", name, err)
		require.Equal(t, tc.field, fe.Field, name)
		require.Equal(t, tc.code, fe.Code, name)
	}
}

// Staff's unlist and relist keep the reason, refuse the repeat and refuse a relist while the number is marked; the do-not-contact
// follow's own unlist stays a no-op when repeated.
func TestUnlistRelist_Reasons(t *testing.T) {
	t.Parallel()
	f, ev, publish, _ := publishFixture(t)
	require.NoError(t, publish.Handle(t.Context(), command.PublishLeadCommand{Event: ev}))
	leads, id := f.leads, platformlead.ID(ev.PlatformLeadID)
	unlist, relist := command.NewUnlistLeadHandler(leads, nowFunc), relistOver(f)

	require.ErrorIs(t, relist.Handle(t.Context(), command.RelistLeadCommand{LeadID: id, Reason: "x"}), command.ErrAlreadyListed)
	_, ok := fieldcheck.Of(unlist.Handle(t.Context(), command.UnlistLeadCommand{LeadID: id, RefuseIfUnlisted: true}))
	require.True(t, ok, "staff must give a reason")

	require.NoError(t, unlist.Handle(t.Context(), command.UnlistLeadCommand{LeadID: id, Reason: "duplicate of another", RefuseIfUnlisted: true}))
	l, _ := leads.GetByID(t.Context(), id)
	require.Equal(t, platformlead.Unlisted, l.ListingState())
	require.Equal(t, "duplicate of another", l.Listing().UnlistedReason)
	require.ErrorIs(t, unlist.Handle(t.Context(), command.UnlistLeadCommand{LeadID: id, Reason: "again", RefuseIfUnlisted: true}), command.ErrAlreadyUnlisted)
	require.NoError(t, unlist.Handle(t.Context(), command.UnlistLeadCommand{LeadID: id, Reason: "do_not_contact"}), "the follow's repeat is a no-op")

	require.NoError(t, relist.Handle(t.Context(), command.RelistLeadCommand{LeadID: id, Reason: "mistake"}))
	l, _ = leads.GetByID(t.Context(), id)
	require.Equal(t, platformlead.Listed, l.ListingState())

	// marked: the lead follows the mark off the marketplace and a relist refuses
	require.NoError(t, command.NewFollowDoNotContactHandler(leads, leads, nowFunc).Handle(t.Context(), command.FollowDoNotContactCommand{Mobile: l.Form().MobileE164(), Version: 1, On: true}))
	err := relist.Handle(t.Context(), command.RelistLeadCommand{LeadID: id, Reason: "try"})
	require.ErrorIs(t, err, unverifiedcontact.ErrDoNotContact)
	l, _ = leads.GetByID(t.Context(), id)
	require.Equal(t, platformlead.Unlisted, l.ListingState())
}

func TestSetTier_RefusalsAndStamp(t *testing.T) {
	t.Parallel()
	w := &recordingTierWriter{}
	h := command.NewSetTierHandler(w, nowFunc)
	by := unverifiedcontact.MembershipID(ids.NewV7().String())
	require.ErrorIs(t, h.Handle(t.Context(), command.SetTierCommand{Tier: "gold", DefaultSaleLimit: 3, Reason: "x", By: by}), command.ErrTierNotFound)
	for name, c := range map[string]struct {
		cmd         command.SetTierCommand
		field, code string
	}{
		"reason": {command.SetTierCommand{Tier: platformlead.TierStandard, DefaultSaleLimit: 3, By: by}, "reason", "required"},
		"limit":  {command.SetTierCommand{Tier: platformlead.TierStandard, Reason: "x", By: by}, "default_sale_limit", "invalid_sale_limit"},
		"price":  {command.SetTierCommand{Tier: platformlead.TierStandard, DefaultSaleLimit: 3, BasePricePaisa: -1, Reason: "x", By: by}, "base_price_paisa", "invalid_price"},
	} {
		fe, ok := fieldcheck.Of(h.Handle(t.Context(), c.cmd))
		require.True(t, ok, name)
		require.Equal(t, c.field, fe.Field, name)
		require.Equal(t, c.code, fe.Code, name)
	}
	require.Empty(t, w.calls, "a refusal writes nothing")
	require.NoError(t, h.Handle(t.Context(), command.SetTierCommand{Tier: platformlead.TierPriority, DefaultSaleLimit: 3, BasePricePaisa: 90000, Reason: "pricing review", By: by}))
	require.Equal(t, []string{"priority:3:90000"}, w.calls)
}

type recordingTierWriter struct{ calls []string }

func (w *recordingTierWriter) SetTier(_ context.Context, code platformlead.Tier, limit int, price int64, _ unverifiedcontact.MembershipID, _ time.Time) error {
	w.calls = append(w.calls, fmt.Sprintf("%s:%d:%d", code, limit, price))
	return nil
}

type reverifyRig struct {
	leads    *platformtest.FakePlatformLeadRepository
	contacts *platformtest.FakeUnverifiedContactRepository
	calls    *platformtest.FakeVerificationCallRepository
	outbox   *platformtest.FakeOutbox
	h        command.ReverifyContactHandler
	lead     platformlead.ID
	contact  unverifiedcontact.ID
	staff    unverifiedcontact.MembershipID
	at       time.Time
}

func newReverifyRig(t *testing.T) reverifyRig {
	t.Helper()
	leads, contacts := platformtest.NewFakePlatformLeadRepository(), platformtest.NewFakeUnverifiedContactRepository()
	calls, outbox := platformtest.NewFakeVerificationCallRepository(), platformtest.NewFakeOutbox()
	staff := unverifiedcontact.MembershipID(ids.NewV7().String())
	contactID, leadID := unverifiedcontact.ID(ids.NewV7().String()), platformlead.ID(ids.NewV7().String())
	c, err := unverifiedcontact.New(contactID, sampleForm(t), staff, nowFunc())
	require.NoError(t, err)
	require.NoError(t, contacts.Add(t.Context(), c))
	l, err := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), staff, platformleadtest.Publish(), nowFunc())
	require.NoError(t, err)
	require.NoError(t, leads.Add(t.Context(), l))
	at := nowFunc().Add(48 * time.Hour)
	h := command.NewReverifyContactHandler(platformtest.NewFakeUnitOfWork(contacts), leads, contacts, calls, outbox, func() time.Time { return at },
		func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
	return reverifyRig{leads: leads, contacts: contacts, calls: calls, outbox: outbox, h: h, lead: leadID, contact: contactID, staff: staff, at: at}
}

// The contact's handler logs the call with its consent and enqueues the event, and touches no lead; the lead's own handler, driven
// by that event, moves last_verified_at once (a repeat, or an older event, is a no-op).
func TestReverify_LeadMovesByEvent(t *testing.T) {
	t.Parallel()
	r := newReverifyRig(t)
	before, _ := r.leads.GetByID(t.Context(), r.lead)
	callID, err := r.h.Handle(t.Context(), command.ReverifyContactCommand{LeadID: r.lead, ConsentGiven: true, Notes: "asked again", By: r.staff})
	require.NoError(t, err)

	after, _ := r.leads.GetByID(t.Context(), r.lead)
	require.Equal(t, before.Listing().LastVerifiedAt, after.Listing().LastVerifiedAt, "the contact's handler does not touch the lead")
	calls, _ := r.calls.ListByContact(t.Context(), r.contact)
	require.Len(t, calls, 1)
	require.Equal(t, callID, calls[0].ID())
	require.NotNil(t, calls[0].ConsentGiven())
	require.True(t, *calls[0].ConsentGiven())
	require.Len(t, r.outbox.Events, 1)
	ev, ok := r.outbox.Events[0].(integrationevents.ContactReverifiedV1)
	require.True(t, ok)
	require.Equal(t, r.lead.String(), ev.PlatformLeadID)
	require.Equal(t, callID.String(), ev.CallID)

	lead := command.NewReverifyLeadHandler(r.leads)
	for range 2 { // the second is a replayed delivery
		require.NoError(t, lead.Handle(t.Context(), ev))
	}
	moved, _ := r.leads.GetByID(t.Context(), r.lead)
	require.Equal(t, r.at.UTC(), moved.Listing().LastVerifiedAt.UTC())
	require.NotNil(t, moved.Listing().Consent)
	require.Equal(t, r.staff, moved.Listing().Consent.AskedBy)
	version := moved.Listing().Version

	older := ev
	older.OccurredAtUTC, older.ConsentAt = r.at.Add(-time.Hour), r.at.Add(-time.Hour)
	require.NoError(t, lead.Handle(t.Context(), older))
	again, _ := r.leads.GetByID(t.Context(), r.lead)
	require.Equal(t, version, again.Listing().Version, "an older re-verify changes nothing")
}

func TestReverify_RefusesWithoutConsentAndWhileMarked(t *testing.T) {
	t.Parallel()
	r := newReverifyRig(t)
	_, err := r.h.Handle(t.Context(), command.ReverifyContactCommand{LeadID: r.lead, By: r.staff})
	fe, ok := fieldcheck.Of(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, "consent_given", fe.Field)
	require.Equal(t, "consent_required", fe.Code)
	require.Empty(t, r.outbox.Events)

	_, err = r.h.Handle(t.Context(), command.ReverifyContactCommand{LeadID: platformlead.ID(ids.NewV7().String()), ConsentGiven: true, By: r.staff})
	require.ErrorIs(t, err, platformlead.ErrNotFound)

	mobile := donotcontact.ID(sampleForm(t).MobileE164())
	r.contacts.Numbers.Store[mobile] = donotcontact.Snapshot{ID: mobile, On: true, Reason: "asked to stop", Version: 1, By: r.staff, At: nowFunc()}
	_, err = r.h.Handle(t.Context(), command.ReverifyContactCommand{LeadID: r.lead, ConsentGiven: true, By: r.staff})
	require.ErrorIs(t, err, unverifiedcontact.ErrDoNotContact)
	require.Empty(t, r.outbox.Events)
}

func relistOver(f verifyFixture) command.RelistLeadHandler {
	return command.NewRelistLeadHandler(platformtest.NewFakeUnitOfWork(f.contacts, f.leads), f.contacts, platformtest.NewFakeMobileRegistry(f.contacts), f.leads, nowFunc)
}

// A relist reads the number's mark from the register under the number's lock, not from the lead's own copy of it: a mark committed whose
// follower has not reached the lead yet still refuses, so the lead is never listed behind a number that said stop.
func TestRelist_ReadsTheRegistersMarkNotTheLeadsCopy(t *testing.T) {
	t.Parallel()
	f, ev, publish, _ := publishFixture(t)
	require.NoError(t, publish.Handle(t.Context(), command.PublishLeadCommand{Event: ev}))
	id := platformlead.ID(ev.PlatformLeadID)
	require.NoError(t, command.NewUnlistLeadHandler(f.leads, nowFunc).Handle(t.Context(), command.UnlistLeadCommand{LeadID: id, Reason: "checking the number", RefuseIfUnlisted: true}))

	markNumber(t, f.contacts, f.contact, f.agent) // the follower has not run: the lead still holds no mark
	l, _ := f.leads.GetByID(t.Context(), id)
	require.False(t, l.DoNotContactOn())

	err := relistOver(f).Handle(t.Context(), command.RelistLeadCommand{LeadID: id, Reason: "all clear"})
	require.ErrorIs(t, err, unverifiedcontact.ErrDoNotContact)
	l, _ = f.leads.GetByID(t.Context(), id)
	require.Equal(t, platformlead.Unlisted, l.ListingState())
}

func TestSetDiscountRule_RefusalsAndStamp(t *testing.T) {
	t.Parallel()
	w := &recordingRuleWriter{}
	h := command.NewSetDiscountRuleHandler(w, nowFunc)
	by := unverifiedcontact.MembershipID(ids.NewV7().String())
	for field, cmd := range map[string]command.SetDiscountRuleCommand{
		"reason":        {PerShareBps: 500, CapBps: 3000, By: by},
		"per_share_bps": {PerShareBps: 5001, Reason: "x", By: by},
		"cap_bps":       {CapBps: -1, Reason: "x", By: by},
	} {
		fe, ok := fieldcheck.Of(h.Handle(t.Context(), cmd))
		require.True(t, ok, field)
		require.Equal(t, field, fe.Field)
	}
	require.Empty(t, w.rules, "a refusal writes nothing")
	require.NoError(t, h.Handle(t.Context(), command.SetDiscountRuleCommand{PerShareBps: 1000, CapBps: 2000, Reason: "review", By: by}))
	require.Equal(t, []platformlead.VolumeDiscount{{PerShareBps: 1000, CapBps: 2000}}, w.rules)
}

type recordingRuleWriter struct{ rules []platformlead.VolumeDiscount }

func (w *recordingRuleWriter) SetDiscountRule(_ context.Context, rule platformlead.VolumeDiscount, _ unverifiedcontact.MembershipID, _ time.Time) error {
	w.rules = append(w.rules, rule)
	return nil
}
