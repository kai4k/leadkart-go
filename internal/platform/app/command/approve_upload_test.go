package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

func seededUpload(t *testing.T, uploads *platformtest.FakeContactUploadRepository) contactupload.ID {
	t.Helper()
	id := contactupload.ID(ids.NewV7().String())
	u, err := contactupload.New(id, "april.xlsx", unverifiedcontact.MembershipID(ids.NewV7().String()), nowFunc())
	require.NoError(t, err)
	require.NoError(t, u.AddChunk(2, 2))
	require.NoError(t, uploads.Add(t.Context(), u))
	return id
}

func TestApproveUpload_Once(t *testing.T) {
	t.Parallel()
	uploads := platformtest.NewFakeContactUploadRepository()
	outbox := platformtest.NewFakeOutbox()
	h := command.NewApproveUploadHandler(platformtest.NewFakeUnitOfWork(uploads), uploads, platformtest.NewFakeTierReader(), outbox, nowFunc)
	id := seededUpload(t, uploads)
	by := unverifiedcontact.MembershipID(ids.NewV7().String())
	limit := 4
	cmd := command.ApproveUploadCommand{UploadID: id, Tier: platformlead.TierPriority, SaleLimit: &limit, Reason: "called them all", By: by}

	require.NoError(t, h.Handle(t.Context(), cmd))
	got, err := uploads.GetByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, got.Approval())
	require.Len(t, outbox.Events, 1)
	ev, ok := outbox.Events[0].(integrationevents.ContactUploadApprovedV1)
	require.True(t, ok, "event %T", outbox.Events[0])
	require.Equal(t, id.String(), ev.UploadID)
	require.Equal(t, "priority", ev.Tier)
	require.Equal(t, 4, *ev.SaleLimit)
	require.Equal(t, by.String(), ev.ByMembershipID)

	// a second approval is refused and sends nothing
	err = h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, contactupload.ErrAlreadyApproved)
	require.Len(t, outbox.Events, 1)
}

func TestApproveUpload_RefusesWhatIsWrong(t *testing.T) {
	t.Parallel()
	uploads := platformtest.NewFakeContactUploadRepository()
	outbox := platformtest.NewFakeOutbox()
	h := command.NewApproveUploadHandler(platformtest.NewFakeUnitOfWork(uploads), uploads, platformtest.NewFakeTierReader(), outbox, nowFunc)
	by := unverifiedcontact.MembershipID(ids.NewV7().String())

	err := h.Handle(t.Context(), command.ApproveUploadCommand{UploadID: seededUpload(t, uploads), Tier: platformlead.TierStandard, Reason: " ", By: by})
	fe, ok := fieldcheck.Of(err)
	require.True(t, ok, "got %v", err)
	require.Equal(t, "reason", fe.Field)

	err = h.Handle(t.Context(), command.ApproveUploadCommand{UploadID: contactupload.ID(ids.NewV7().String()), Tier: platformlead.TierStandard, Reason: "r", By: by})
	require.ErrorIs(t, err, contactupload.ErrNotFound)
	require.Empty(t, outbox.Events)
}

// The price and limit are the approval's: a tier changed before the job runs does not move them.
func TestApproveUpload_ATierChangeAfterApprovalMovesNothing(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	contacts := rig.addContact(t, "+919800000001", rig.upload, nil)
	uploads := platformtest.NewFakeContactUploadRepository()
	outbox := platformtest.NewFakeOutbox()
	h := command.NewApproveUploadHandler(platformtest.NewFakeUnitOfWork(uploads), uploads, rig.tiers, outbox, nowFunc)
	u, err := contactupload.New(rig.upload, "april.xlsx", unverifiedcontact.MembershipID(ids.NewV7().String()), nowFunc())
	require.NoError(t, err)
	require.NoError(t, u.AddChunk(1, 1))
	require.NoError(t, uploads.Add(t.Context(), u))
	require.NoError(t, h.Handle(t.Context(), command.ApproveUploadCommand{UploadID: rig.upload, Tier: platformlead.TierStandard, Reason: "called", By: unverifiedcontact.MembershipID(ids.NewV7().String())}))
	approved, ok := outbox.Events[0].(integrationevents.ContactUploadApprovedV1)
	require.True(t, ok)

	want := rig.tiers.Cfg
	rig.tiers.Cfg.BasePricePaisa, rig.tiers.Cfg.DefaultSaleLimit = want.BasePricePaisa*2, want.DefaultSaleLimit+1
	require.NoError(t, rig.h.Handle(t.Context(), approved))

	require.Len(t, rig.outbox.Events, 1, "contact %s", contacts)
	got, ok := rig.outbox.Events[0].(integrationevents.ContactVerifiedV1)
	require.True(t, ok)
	require.Equal(t, want.BasePricePaisa, got.BasePricePaisa)
	require.Equal(t, want.DefaultSaleLimit, got.SaleLimit)
}
