package crmtest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// EditLead changes a seeded lead through the shipped read-modify-write (GetCrmLeadByIDForUpdate, then
// UpdateCrmLead), the shape [MarkConverted] uses: every column of the full parameter set starts at the
// stored value, edit reshapes it. It is the fixture for a lead state the routes refuse to produce, such
// as a customer whose state was never recorded.
func EditLead(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, leadID string, edit func(*db.UpdateCrmLeadParams)) {
	t.Helper()
	id, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		r, err := q.GetCrmLeadByIDForUpdate(ctx, id)
		if err != nil {
			return err
		}
		p := db.UpdateCrmLeadParams{
			Tags:         r.Tags,
			CustomFields: r.CustomFields,
			ID:           r.ID, Stage: r.Stage, Temperature: r.Temperature, AssigneeMembershipID: r.AssigneeMembershipID, AssignedAt: r.AssignedAt,
			ConvertedAt: r.ConvertedAt, ConvertedByMembershipID: r.ConvertedByMembershipID, LostAt: r.LostAt,
			LostByMembershipID: r.LostByMembershipID, LostReason: r.LostReason, LostReasonCode: r.LostReasonCode, ExtraProfile: r.ExtraProfile,
			ContactName: r.ContactName, PhoneE164: r.PhoneE164, City: r.City, District: r.District, StateCode: r.StateCode,
			Pincode: r.Pincode, BusinessType: r.BusinessType, MedicineSystem: r.MedicineSystem, OrderValue: r.OrderValue,
			BuyTimeline: r.BuyTimeline, HasDrugLicence: r.HasDrugLicence, HasGst: r.HasGst, GstVerified: r.GstVerified,
			ProductRanges: r.ProductRanges, DosageForms: r.DosageForms, AssignmentVersion: r.AssignmentVersion,
			ProfileUpdatedAt: r.ProfileUpdatedAt, ProfileUpdatedByMembershipID: r.ProfileUpdatedByMembershipID,
			Gstin: r.Gstin, AddressLine1: r.AddressLine1, AddressLine2: r.AddressLine2, DrugLicenceNumbers: r.DrugLicenceNumbers,
			ContactPerson: r.ContactPerson, PendingOwnerMobile: r.PendingOwnerMobile, PendingOwnerEmail: r.PendingOwnerEmail,
		}
		edit(&p)
		return q.UpdateCrmLead(ctx, p)
	}), "crmtest.EditLead(%s)", leadID)
}
