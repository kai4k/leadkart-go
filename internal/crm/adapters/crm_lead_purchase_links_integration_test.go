//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// A bought number the company already holds is attached to the lead holding it: one lead, the purchase
// found through the link, a replay answers the same lead and writes nothing, and a number nobody holds
// is a lead of its own as before.
//
// SQL-contract: InsertLeadPurchaseLink, GetLeadIDByPurchaseLink, GetBySourcePurchaseID's link fallback.
func TestIngest_AttachesToTheLeadHoldingThePhone(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenancy.ID(ids.NewV7().String())
	h := command.NewIngestPurchasedLeadHandler(repo, repo, adapters.NewAssignmentHistoryRepository(pool, pg.NewTransactor(pool)), pg.NewTransactor(pool), everyoneActive{}, time.Now, func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }, func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })

	holder, err := crmlead.NewManual(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{
		ContactName: "Already Here", PhoneE164: "+919876543299", Pincode: "411001"}, uuid.NewString(), time.Now())
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, holder))

	purchase, platformLead := uuid.NewString(), uuid.NewString()
	snap := crmlead.PurchaseSnapshot{PurchaseID: purchase, PlatformLeadID: platformLead, ContactName: "Bought Name",
		MobileE164: "+919876543299", PinCode: "411001", State: "Maharashtra", PurchasedByMembershipID: uuid.NewString()}
	cmd := command.IngestPurchasedLeadCommand{PurchaseID: purchase, TenantID: tid, PlatformLeadID: platformLead, Snapshot: snap}

	out, err := h.Handle(ctx, cmd)
	require.NoError(t, err)
	require.True(t, out.Attached)
	require.Equal(t, holder.ID(), out.LeadID)

	found, err := repo.GetBySourcePurchaseID(ctx, tid, purchase)
	require.NoError(t, err)
	require.Equal(t, holder.ID(), found.ID(), "the purchase finds the lead that holds the number")
	require.Equal(t, "Already Here", found.Profile().ContactName, "the holder's profile is left as it is")

	again, err := h.Handle(ctx, cmd)
	require.NoError(t, err)
	require.True(t, again.AlreadyExisted)
	require.Equal(t, holder.ID(), again.LeadID)

	// A purchase of a number nobody holds is a lead of its own.
	fresh := uuid.NewString()
	snap2 := snap
	snap2.PurchaseID, snap2.MobileE164 = fresh, "+919876543288"
	out2, err := h.Handle(ctx, command.IngestPurchasedLeadCommand{PurchaseID: fresh, TenantID: tid, PlatformLeadID: platformLead, Snapshot: snap2})
	require.NoError(t, err)
	require.False(t, out2.Attached)
	require.NotEqual(t, holder.ID(), out2.LeadID)

	replay, err := h.Handle(ctx, command.IngestPurchasedLeadCommand{PurchaseID: fresh, TenantID: tid, PlatformLeadID: platformLead, Snapshot: snap2})
	require.NoError(t, err)
	require.True(t, replay.AlreadyExisted)
	require.Equal(t, out2.LeadID, replay.LeadID)
	_, err = repo.GetBySourcePurchaseID(ctx, tenancy.ID(ids.NewV7().String()), fresh)
	require.ErrorIs(t, err, crmlead.ErrNotFound)

	// Another company never sees the link.
	_, err = repo.GetBySourcePurchaseID(ctx, tenancy.ID(ids.NewV7().String()), purchase)
	require.ErrorIs(t, err, crmlead.ErrNotFound)
}
