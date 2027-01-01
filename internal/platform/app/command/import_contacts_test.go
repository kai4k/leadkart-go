package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

type importRig struct {
	contacts *platformtest.FakeUnverifiedContactRepository
	uploads  *platformtest.FakeContactUploadRepository
	mobiles  *platformtest.FakeMobileRegistry
	h        command.ImportContactsHandler
	by       unverifiedcontact.MembershipID
	importID uuid.UUID
}

func newImportRig() importRig {
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	uploads := platformtest.NewFakeContactUploadRepository()
	mobiles := platformtest.NewFakeMobileRegistry(contacts)
	return importRig{
		contacts: contacts, uploads: uploads, mobiles: mobiles,
		h: command.NewImportContactsHandler(platformtest.NewFakeUnitOfWork(contacts, uploads), contacts, uploads, mobiles, nowFunc,
			func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }),
		by: unverifiedcontact.MembershipID(ids.NewV7().String()), importID: uuid.New(),
	}
}

func importRow(mobile string) command.ImportContactRow {
	return command.ImportContactRow{
		ContactName: "Row Pharma", MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: "PCD", MedicineSystem: "Allopathic", OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
}

func (r importRig) chunk(dry bool, rows ...command.ImportContactRow) command.ImportContactsCommand {
	return command.ImportContactsCommand{
		By: r.by, CommandID: uuid.New(),
		Request: bulkimport.Request[command.ImportContactRow]{DryRun: dry, ImportID: r.importID, FileName: "april.xlsx", Rows: rows},
	}
}

func codesOf(res []bulkimport.RowResult, i int, field string) []string { return res[i].Errors[field] }

func TestImportContacts_DryRunVerdicts(t *testing.T) {
	t.Parallel()
	rig := newImportRig()
	// a live contact and a lead already hold two of the numbers; the file repeats a third
	held := rig.contactFor(t, "+919811100001")
	_ = held
	rig.mobiles.Leads["+919811100002"] = unverifiedcontact.Holder{Kind: unverifiedcontact.HolderLead, ID: uuid.NewString()}
	bad := importRow("+919811100004")
	bad.ContactName = ""
	out, err := rig.h.Handle(t.Context(), rig.chunk(true,
		importRow("+919811100001"), importRow("+919811100002"), importRow("+919811100003"), importRow("+919811100003"), bad))
	require.NoError(t, err)
	r := out.Results
	require.Equal(t, []string{"contact_duplicate"}, codesOf(r, 0, "mobile_e164"))
	require.Equal(t, []string{"contact_duplicate"}, codesOf(r, 1, "mobile_e164"))
	require.True(t, r[2].OK)
	require.Equal(t, []string{"duplicate_in_import"}, codesOf(r, 3, "mobile_e164"))
	require.Equal(t, []string{"required"}, codesOf(r, 4, "contact_name"))
	require.Empty(t, rig.uploads.Store, "a dry run writes nothing")
	require.Len(t, rig.contacts.Store, 1)
}

func (r importRig) contactFor(t *testing.T, mobile string) unverifiedcontact.ID {
	t.Helper()
	c, err := unverifiedcontact.New(unverifiedcontact.ID(ids.NewV7().String()), sampleFormWith(t, mobile), r.by, nowFunc())
	require.NoError(t, err)
	require.NoError(t, r.contacts.Add(t.Context(), c))
	return c.ID()
}

func TestImportContacts_RowFieldIsMobileE164(t *testing.T) {
	t.Parallel()
	rig := newImportRig()
	row := importRow("98111 00001")
	out, err := rig.h.Handle(t.Context(), rig.chunk(true, row))
	require.NoError(t, err)
	require.NotEmpty(t, codesOf(out.Results, 0, "mobile_e164"), "a mobile that is not E.164 is named by mobile_e164")
	require.Empty(t, codesOf(out.Results, 0, "mobile"))
}

func TestImportContacts_DoNotContactNumberIsRefusedPerRow(t *testing.T) {
	t.Parallel()
	rig := newImportRig()
	require.NoError(t, rig.markNumber(t, "+919811100009"))
	out, err := rig.h.Handle(t.Context(), rig.chunk(true, importRow("+919811100009")))
	require.NoError(t, err)
	require.Equal(t, []string{"do_not_contact"}, codesOf(out.Results, 0, "mobile_e164"))
}

func TestImportContacts_CommitAllOrNothing(t *testing.T) {
	t.Parallel()
	rig := newImportRig()
	bad := importRow("+919811100012")
	bad.City = ""
	_, err := rig.h.Handle(t.Context(), rig.chunk(false, importRow("+919811100011"), bad))
	var refused *bulkimport.RefusedError
	require.ErrorAs(t, err, &refused)
	require.Len(t, refused.Results, 2)
	require.True(t, refused.Results[0].OK)
	require.False(t, refused.Results[1].OK)
	require.Empty(t, rig.contacts.Store, "nothing is written when any row fails")
	require.Empty(t, rig.uploads.Store)
}

func TestImportContacts_CommitCreatesContactsAndExtendsTheUpload(t *testing.T) {
	t.Parallel()
	rig := newImportRig()
	out, err := rig.h.Handle(t.Context(), rig.chunk(false, importRow("+919811100021"), importRow("+919811100022")))
	require.NoError(t, err)
	require.Len(t, out.Results, 2)
	for _, res := range out.Results {
		require.True(t, res.OK)
		c, err := rig.contacts.GetByID(t.Context(), unverifiedcontact.ID(res.ID))
		require.NoError(t, err)
		require.Equal(t, rig.importID.String(), c.UploadID())
		require.Equal(t, rig.by, c.CreatedByMembershipID())
	}
	// the second chunk of the same import extends the upload rather than starting another
	_, err = rig.h.Handle(t.Context(), rig.chunk(false, importRow("+919811100023")))
	require.NoError(t, err)
	u, err := rig.uploads.GetByID(t.Context(), contactupload.ID(rig.importID.String()))
	require.NoError(t, err)
	require.Equal(t, 3, u.Rows())
	require.Equal(t, 3, u.Created())
	require.Equal(t, "april.xlsx", u.FileName())
	require.Len(t, rig.uploads.Store, 1)
}

func TestImportContacts_CommitNeedsACommandID(t *testing.T) {
	t.Parallel()
	rig := newImportRig()
	cmd := rig.chunk(false, importRow("+919811100031"))
	cmd.CommandID = uuid.Nil
	_, err := rig.h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
	require.Empty(t, rig.contacts.Store)
}

func sampleFormWith(t *testing.T, mobile string) leadform.Form {
	t.Helper()
	f, err := leadform.New(leadform.Input{
		ContactName: "Held Pharma", MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: leadform.BusinessTypePCD, MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue: leadform.OrderValueUpto25000, BuyTimeline: leadform.BuyTimelineWithin15Days,
	})
	require.NoError(t, err)
	return f
}

// markNumber puts the number on the do-not-contact register.
func (r importRig) markNumber(t *testing.T, mobile string) error {
	t.Helper()
	r.contacts.Numbers.Store[donotcontact.ID(mobile)] = donotcontact.Snapshot{ID: donotcontact.ID(mobile), On: true, Reason: "asked us to stop", Version: 1, By: r.by, At: nowFunc()}
	return nil
}

// An approved upload takes no more chunks: its approval covered the contacts that existed then, and a later one would sit unverified
// in an upload that reads approved.
func TestImportContacts_AnApprovedUploadTakesNoMoreChunks(t *testing.T) {
	t.Parallel()
	rig := newImportRig()
	_, err := rig.h.Handle(t.Context(), rig.chunk(false, importRow("+919811100041")))
	require.NoError(t, err)
	require.NoError(t, rig.uploads.UpdateByID(t.Context(), contactupload.ID(rig.importID.String()), func(u *contactupload.Upload) (bool, error) {
		return true, u.Approve(contactupload.Approval{Tier: platformlead.TierStandard, Reason: "ok"}, platformtest.NewFakeTierReader().Cfg, rig.by, nowFunc())
	}))
	_, err = rig.h.Handle(t.Context(), rig.chunk(false, importRow("+919811100042")))
	require.ErrorIs(t, err, contactupload.ErrAlreadyApproved)
	require.Len(t, rig.contacts.Store, 1, "the refused chunk wrote nothing")
}

// A second staff member cannot add to someone else's upload by guessing or reusing its import id.
func TestImportContacts_AnotherStaffMembersChunkIsRefused(t *testing.T) {
	t.Parallel()
	rig := newImportRig()
	_, err := rig.h.Handle(t.Context(), rig.chunk(false, importRow("+919811100051")))
	require.NoError(t, err)
	other := rig.chunk(false, importRow("+919811100052"))
	other.By = unverifiedcontact.MembershipID(ids.NewV7().String())
	_, err = rig.h.Handle(t.Context(), other)
	require.ErrorIs(t, err, contactupload.ErrNotUploader)
	require.Len(t, rig.contacts.Store, 1)
}
