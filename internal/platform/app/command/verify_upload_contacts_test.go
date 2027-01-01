package command_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// fakeOpenContacts lists an upload's open contacts as the adapter does: in id order after the cursor, the marked numbers left out.
type fakeOpenContacts struct {
	contacts *platformtest.FakeUnverifiedContactRepository
}

func (f fakeOpenContacts) OpenContactIDs(ctx context.Context, upload contactupload.ID, createdThrough time.Time, after unverifiedcontact.ID, limit int) ([]unverifiedcontact.ID, error) {
	var out []unverifiedcontact.ID
	for id, c := range f.contacts.Store {
		if c.UploadID() != upload.String() || id <= after || c.CreatedAt().After(createdThrough) {
			continue
		}
		switch c.State() {
		case unverifiedcontact.StateNew, unverifiedcontact.StateInCall, unverifiedcontact.StateBusy:
		case unverifiedcontact.StateVerified, unverifiedcontact.StateRejected:
			continue
		}
		if n, _ := f.contacts.Numbers.GetByID(ctx, donotcontact.ID(c.Form().MobileE164())); n != nil && n.On() {
			continue
		}
		out = append(out, id)
	}
	slices.SortFunc(out, cmp.Compare)
	return out[:min(limit, len(out))], nil
}

type uploadRig struct {
	tiers    *platformtest.FakeTierReader
	contacts *platformtest.FakeUnverifiedContactRepository
	calls    *platformtest.FakeVerificationCallRepository
	outbox   *platformtest.FakeOutbox
	h        command.VerifyUploadContactsHandler
	upload   contactupload.ID
	ev       integrationevents.ContactUploadApprovedV1
}

func newUploadRig(t *testing.T) uploadRig {
	t.Helper()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	calls := platformtest.NewFakeVerificationCallRepository()
	outbox := platformtest.NewFakeOutbox()
	uow := platformtest.NewFakeUnitOfWork(contacts)
	tiers := platformtest.NewFakeTierReader()
	one := command.NewVerifyUploadContactHandler(uow, contacts, calls, outbox, nowFunc,
		func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	h := command.NewVerifyUploadContactsHandler(fakeOpenContacts{contacts}, one, 2)
	id := contactupload.ID(ids.NewV7().String())
	by := ids.NewV7().String()
	return uploadRig{tiers: tiers, contacts: contacts, calls: calls, outbox: outbox, h: h, upload: id, ev: integrationevents.ContactUploadApprovedV1{
		UploadID: id.String(), Tier: "standard", SaleLimit: &tiers.Cfg.DefaultSaleLimit, BasePricePaisa: tiers.Cfg.BasePricePaisa, Reason: "called", ByMembershipID: by, OccurredAtUTC: nowFunc(),
	}}
}

func (r uploadRig) addContact(t *testing.T, mobile string, upload contactupload.ID, move func(*unverifiedcontact.UnverifiedContact)) unverifiedcontact.ID {
	t.Helper()
	return r.addContactAtWith(t, mobile, upload, nowFunc(), move)
}

func (r uploadRig) addContactAt(t *testing.T, mobile string, upload contactupload.ID, at time.Time) unverifiedcontact.ID {
	t.Helper()
	return r.addContactAtWith(t, mobile, upload, at, nil)
}

func (r uploadRig) addContactAtWith(t *testing.T, mobile string, upload contactupload.ID, at time.Time, move func(*unverifiedcontact.UnverifiedContact)) unverifiedcontact.ID {
	t.Helper()
	c, err := unverifiedcontact.NewInUpload(unverifiedcontact.ID(ids.NewV7().String()), sampleFormWith(t, mobile),
		unverifiedcontact.MembershipID(ids.NewV7().String()), upload.String(), at)
	require.NoError(t, err)
	if move != nil {
		move(c)
	}
	require.NoError(t, r.contacts.Add(t.Context(), c))
	return c.ID()
}

func TestVerifyUploadContact_WritesOnlyTheContact(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	id := rig.addContact(t, "+919822200001", rig.upload, nil)
	require.NoError(t, rig.h.Handle(t.Context(), rig.ev))

	c, err := rig.contacts.GetByID(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, unverifiedcontact.StateVerified, c.State())
	require.NotEmpty(t, c.PlatformLeadID())
	require.Equal(t, rig.ev.ByMembershipID, c.VerifiedByMembershipID().String())
	require.Len(t, rig.outbox.Events, 1)
	ev, ok := rig.outbox.Events[0].(integrationevents.ContactVerifiedV1)
	require.True(t, ok)
	require.Equal(t, "batch", ev.VerifiedVia)
	require.Empty(t, ev.ConsentAskedBy, "a batch verification asks no consent")
	require.True(t, ev.ConsentAt.IsZero())
	require.Equal(t, c.PlatformLeadID(), ev.PlatformLeadID)
	require.Equal(t, 6, ev.SaleLimit, "the tier's default, snapshotted")
}

func TestVerifyUploadContacts_SkipsTerminalAndDnc(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	other := contactupload.ID(ids.NewV7().String())
	open := []unverifiedcontact.ID{
		rig.addContact(t, "+919822200011", rig.upload, nil),
		rig.addContact(t, "+919822200012", rig.upload, func(c *unverifiedcontact.UnverifiedContact) { require.NoError(t, c.StartCall(nowFunc())) }),
		rig.addContact(t, "+919822200013", rig.upload, func(c *unverifiedcontact.UnverifiedContact) {
			require.NoError(t, c.StartCall(nowFunc()))
			require.NoError(t, c.MarkBusy(nowFunc().Add(3600e9), nowFunc().Add(7200e9), nowFunc()))
		}),
	}
	rejected := rig.addContact(t, "+919822200014", rig.upload, func(c *unverifiedcontact.UnverifiedContact) {
		require.NoError(t, c.MarkRejected(unverifiedcontact.ReasonOther, "no", unverifiedcontact.MembershipID(ids.NewV7().String()), nowFunc()))
	})
	marked := rig.addContact(t, "+919822200015", rig.upload, nil)
	rig.contacts.Numbers.Store["+919822200015"] = donotcontact.Snapshot{ID: "+919822200015", On: true, Reason: "stop", Version: 1, By: unverifiedcontact.MembershipID(ids.NewV7().String()), At: nowFunc()}
	elsewhere := rig.addContact(t, "+919822200016", other, nil)

	require.NoError(t, rig.h.Handle(t.Context(), rig.ev))
	for _, id := range open {
		c, _ := rig.contacts.GetByID(t.Context(), id)
		require.Equal(t, unverifiedcontact.StateVerified, c.State(), "open contact %s", id)
	}
	for id, want := range map[unverifiedcontact.ID]unverifiedcontact.State{
		rejected: unverifiedcontact.StateRejected, marked: unverifiedcontact.StateNew, elsewhere: unverifiedcontact.StateNew,
	} {
		c, _ := rig.contacts.GetByID(t.Context(), id)
		require.Equal(t, want, c.State())
	}
	require.Len(t, rig.outbox.Events, 3)

	// the same event again changes nothing: the verified ones are terminal, the marked one stays out
	require.NoError(t, rig.h.Handle(t.Context(), rig.ev))
	require.Len(t, rig.outbox.Events, 3)
}

// A contact that landed after the approval was given is not the approver's to verify: the run covers what existed then, and a
// replayed approval event leaves the late one in the queue.
func TestVerifyUploadContacts_LeavesContactsAddedAfterTheApproval(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	before := rig.addContact(t, "+919822200021", rig.upload, nil)
	late := rig.addContactAt(t, "+919822200022", rig.upload, rig.ev.OccurredAtUTC.Add(time.Minute))
	require.NoError(t, rig.h.Handle(t.Context(), rig.ev))
	require.NoError(t, rig.h.Handle(t.Context(), rig.ev), "a replayed approval is the same run")

	c, _ := rig.contacts.GetByID(t.Context(), before)
	require.Equal(t, unverifiedcontact.StateVerified, c.State())
	c, _ = rig.contacts.GetByID(t.Context(), late)
	require.Equal(t, unverifiedcontact.StateNew, c.State(), "a contact added after the approval stays in the queue")
}

// poisoned fails the update of one contact, as an invariant that cannot be met does.
type poisoned struct {
	unverifiedcontact.Repository
	bad unverifiedcontact.ID
}

func (p poisoned) UpdateByID(ctx context.Context, id unverifiedcontact.ID, fn func(*unverifiedcontact.UnverifiedContact) (bool, error)) error {
	if id == p.bad {
		return errors.New("poison contact")
	}
	return p.Repository.UpdateByID(ctx, id, fn)
}

// One contact that cannot be verified does not stall the run: the others are verified, and the failure is returned naming it, so the
// event's dead letter records which contact.
func TestVerifyUploadContacts_OneBadContactDoesNotStallTheRun(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	a := rig.addContact(t, "+919822200031", rig.upload, nil)
	bad := rig.addContact(t, "+919822200032", rig.upload, nil)
	z := rig.addContact(t, "+919822200033", rig.upload, nil)
	one := command.NewVerifyUploadContactHandler(platformtest.NewFakeUnitOfWork(rig.contacts), poisoned{rig.contacts, bad}, rig.calls, rig.outbox, nowFunc,
		func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	h := command.NewVerifyUploadContactsHandler(fakeOpenContacts{rig.contacts}, one, 1)

	err := h.Handle(t.Context(), rig.ev)
	require.ErrorContains(t, err, bad.String())
	for _, id := range []unverifiedcontact.ID{a, z} {
		c, _ := rig.contacts.GetByID(t.Context(), id)
		require.Equal(t, unverifiedcontact.StateVerified, c.State())
	}
	c, _ := rig.contacts.GetByID(t.Context(), bad)
	require.Equal(t, unverifiedcontact.StateNew, c.State())
}

func (r uploadRig) logCall(t *testing.T, contact unverifiedcontact.ID, consent bool, at time.Time) {
	t.Helper()
	call, err := verificationcall.New(verificationcall.ID(ids.NewV7().String()), contact, verificationcall.OutcomeVerified, "", time.Time{}, time.Time{},
		unverifiedcontact.MembershipID(ids.NewV7().String()), at)
	require.NoError(t, err)
	require.NoError(t, call.RecordConsent(consent))
	require.NoError(t, r.calls.Add(t.Context(), call))
}

// A contact who answered No to the consent question on a call is not the approval's to publish (re-review N1): it is skipped under the
// contact's lock, with the reason, and the others are verified. A later call that answers Yes lifts the skip.
func TestVerifyUploadContact_SkipsAContactThatDeclinedOnACall(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	declined := rig.addContact(t, "+919822200041", rig.upload, nil)
	other := rig.addContact(t, "+919822200042", rig.upload, nil)
	rig.logCall(t, declined, false, nowFunc().Add(-time.Hour))

	require.NoError(t, rig.h.Handle(t.Context(), rig.ev))

	c, _ := rig.contacts.GetByID(t.Context(), declined)
	require.NotEqual(t, unverifiedcontact.StateVerified, c.State(), "a contact that said No is not published")
	o, _ := rig.contacts.GetByID(t.Context(), other)
	require.Equal(t, unverifiedcontact.StateVerified, o.State())
	require.Len(t, rig.outbox.Events, 1)

	one := command.NewVerifyUploadContactHandler(platformtest.NewFakeUnitOfWork(rig.contacts), rig.contacts, rig.calls, rig.outbox, nowFunc,
		func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	cmd := command.VerifyUploadContactCommand{ContactID: declined, UploadID: rig.upload, Tier: platformlead.TierStandard, ApprovedBy: unverifiedcontact.MembershipID(rig.ev.ByMembershipID)}
	out, err := one.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, command.UploadContactDeclinedOnCall, out)

	rig.logCall(t, declined, true, nowFunc())
	out, err = one.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, command.UploadContactVerified, out, "the latest answer rules")
}
