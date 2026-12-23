package crmtest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// AssignLeadsToMember gives the company's leads to one member, through the shipped
// ListCrmLeadsForUpdate (row locks) and UpdateCrmLeadOwners (the owner columns
// the relink writes): the assignee and its time change, the version and the
// pending owner keys carry across. It is the fixture for a test that needs the
// customers of an existing order to belong to a rep without driving the
// handover route.
func AssignLeadsToMember(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, membershipID string, leadIDs ...string) {
	t.Helper()
	ids := make([]pgtype.UUID, len(leadIDs))
	for i, id := range leadIDs {
		var err error
		ids[i], err = pgconv.ParseUUID("lead id", id)
		require.NoError(t, err)
	}
	tenantUUID, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	member, err := pgconv.ParseUUID("membership id", membershipID)
	require.NoError(t, err)
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		rows, err := q.ListCrmLeadsForUpdate(ctx, db.ListCrmLeadsForUpdateParams{Ids: ids, TenantID: tenantUUID})
		if err != nil {
			return err
		}
		p := db.UpdateCrmLeadOwnersParams{}
		for _, r := range rows {
			p.Ids = append(p.Ids, r.ID)
			p.AssigneeMembershipIds = append(p.AssigneeMembershipIds, member)
			p.AssignedAts = append(p.AssignedAts, pgconv.PgRequiredTimestamp(time.Now()))
			p.AssignmentVersions = append(p.AssignmentVersions, r.AssignmentVersion)
			p.PendingOwnerMobiles = append(p.PendingOwnerMobiles, assignDeref(r.PendingOwnerMobile))
			p.PendingOwnerEmails = append(p.PendingOwnerEmails, assignDeref(r.PendingOwnerEmail))
		}
		return q.UpdateCrmLeadOwners(ctx, p)
	}), "crmtest.AssignLeadsToMember")
}

// AssignUnassigned gives the first n of the company's unassigned leads (by
// name key, then id) to one member, and returns how many it moved.
func AssignUnassigned(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, membershipID string, n int) int {
	t.Helper()
	tenantUUID, err := pgconv.ParseUUID("tenant id", tenantID.String())
	require.NoError(t, err)
	var ids []pgtype.UUID
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ids, err = db.New(tx).SearchLeadIDsByNameUnassigned(ctx, db.SearchLeadIDsByNameUnassignedParams{TenantID: tenantUUID, NamePrefix: "", RowLimit: int32(n)}) //nolint:gosec // a test's small count
		return err
	}))
	strs := make([]string, len(ids))
	for i, id := range ids {
		strs[i] = uuid.UUID(id.Bytes).String()
	}
	AssignLeadsToMember(ctx, t, pool, tenantID, membershipID, strs...)
	return len(strs)
}

func assignDeref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
