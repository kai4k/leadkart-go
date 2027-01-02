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

// SetLeadAddress forces a lead's first address line and pincode, as a profile edit would leave
// them (empty strings blank them). Like [MarkConverted] it copies the loaded row column for
// column, so nothing else moves.
func SetLeadAddress(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, leadID, address, pincode string) {
	t.Helper()
	id, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	require.NoErrorf(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, q pgx.Tx) error {
		queries := db.New(q)
		row, err := queries.GetCrmLeadByIDForUpdate(ctx, id)
		if err != nil {
			return err
		}
		return queries.UpdateCrmLead(ctx, db.UpdateCrmLeadParams{
			Tags:                         row.Tags,
			CustomFields:                 row.CustomFields,
			ID:                           row.ID,
			Stage:                        row.Stage,
			Temperature:                  row.Temperature,
			AssigneeMembershipID:         row.AssigneeMembershipID,
			AssignedAt:                   row.AssignedAt,
			ConvertedAt:                  row.ConvertedAt,
			ConvertedByMembershipID:      row.ConvertedByMembershipID,
			LostAt:                       row.LostAt,
			LostByMembershipID:           row.LostByMembershipID,
			LostReason:                   row.LostReason,
			LostReasonCode:               row.LostReasonCode,
			ExtraProfile:                 row.ExtraProfile,
			ContactName:                  row.ContactName,
			PhoneE164:                    row.PhoneE164,
			City:                         row.City,
			District:                     row.District,
			StateCode:                    row.StateCode,
			Pincode:                      pincode,
			BusinessType:                 row.BusinessType,
			MedicineSystem:               row.MedicineSystem,
			OrderValue:                   row.OrderValue,
			BuyTimeline:                  row.BuyTimeline,
			HasDrugLicence:               row.HasDrugLicence,
			HasGst:                       row.HasGst,
			GstVerified:                  row.GstVerified,
			ProductRanges:                row.ProductRanges,
			DosageForms:                  row.DosageForms,
			AssignmentVersion:            row.AssignmentVersion,
			ProfileUpdatedAt:             row.ProfileUpdatedAt,
			ProfileUpdatedByMembershipID: row.ProfileUpdatedByMembershipID,
			Gstin:                        row.Gstin,
			AddressLine1:                 &address,
			AddressLine2:                 row.AddressLine2,
			DrugLicenceNumbers:           row.DrugLicenceNumbers,
			ContactPerson:                row.ContactPerson,
			PendingOwnerMobile:           row.PendingOwnerMobile,
			PendingOwnerEmail:            row.PendingOwnerEmail,
		})
	}), "crmtest.SetLeadAddress(%s)", leadID)
}
