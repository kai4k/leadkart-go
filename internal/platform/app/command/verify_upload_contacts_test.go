package command_test

import (
	"cmp"
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// fakeOpenContacts lists an upload's open contacts as the adapter does: in id order after the cursor, the marked numbers left out.
type fakeOpenContacts struct {
	contacts *platformtest.FakeUnverifiedContactRepository
}

func (f fakeOpenContacts) OpenContactIDs(ctx context.Context, upload contactupload.ID, after unverifiedcontact.ID, limit int) ([]unverifiedcontact.ID, error) {
	var out []unverifiedcontact.ID
	for id, c := range f.contacts.Store {
		if c.UploadID() != upload.String() || id <= after {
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
	contacts *platformtest.FakeUnverifiedContactRepository
	outbox   *platformtest.FakeOutbox
	h        command.VerifyUploadContactsHandler
	upload   contactupload.ID
	ev       integrationevents.ContactUploadApprovedV1
}

func newUploadRig(t *testing.T) uploadRig {
	t.Helper()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	outbox := platformtest.NewFakeOutbox()
	uow := platformtest.NewFakeUnitOfWork(contacts)
	one := command.NewVerifyUploadContactHandler(uow, contacts, platformtest.NewFakeTierReader(), outbox, nowFunc,
		func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	h := command.NewVerifyUploadContactsHandler(fakeOpenContacts{contacts}, one, 2)
	id := contactupload.ID(ids.NewV7().String())
	by := ids.NewV7().String()
	return uploadRig{contacts: contacts, outbox: outbox, h: h, upload: id, ev: integrationevents.ContactUploadApprovedV1{
		UploadID: id.String(), Tier: "standard", Reason: "called", ByMembershipID: by, OccurredAtUTC: nowFunc(),
	}}
}

func (r uploadRig) addContact(t *testing.T, mobile string, upload contactupload.ID, move func(*unverifiedcontact.UnverifiedContact)) unverifiedcontact.ID {
	t.Helper()
	c, err := unverifiedcontact.NewInUpload(unverifiedcontact.ID(ids.NewV7().String()), sampleFormWith(t, mobile),
		unverifiedcontact.MembershipID(ids.NewV7().String()), upload.String(), nowFunc())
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
