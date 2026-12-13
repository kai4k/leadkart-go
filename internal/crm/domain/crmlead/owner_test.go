package crmlead_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const (
	ownerMobile = "+919829012345"
	ownerEmail  = "rep@owner.test"
)

func waiting(t *testing.T, keys crmlead.OwnerKeys) *crmlead.CrmLead {
	t.Helper()
	l := imported(t, crmlead.Profile{ContactName: "Sharma Medicals"})
	l.PullEvents()
	require.NoError(t, l.AwaitOwner(keys))
	return l
}

// Lane OW: a customer with no owner misses one (owner: shown, blocks nothing); a lead that is not a
// customer yet sits in the pool and misses none.
func TestMissingFields_OwnerIsACustomersGap(t *testing.T) {
	t.Parallel()
	l := imported(t, crmlead.Profile{ContactName: "Sharma Medicals"})
	require.Contains(t, completeness.Fields(l.MissingFields()), crmlead.FieldOwner)
	require.NoError(t, l.Assign(ids.NewV7().String(), ids.NewV7().String(), "", importNow))
	require.NotContains(t, completeness.Fields(l.MissingFields()), crmlead.FieldOwner)
	lead, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String()), crmlead.Profile{ContactName: "Pool", PhoneE164: "+919876543210"}, "", importNow)
	require.NoError(t, err)
	require.NotContains(t, completeness.Fields(lead.MissingFields()), crmlead.FieldOwner)
	require.Empty(t, completeness.GapOf(completeness.KindCustomer, crmlead.FieldOwner).Blocks)
}

func TestAwaitOwner(t *testing.T) {
	t.Parallel()
	l := waiting(t, crmlead.OwnerKeys{Mobile: ownerMobile, Email: ownerEmail})
	require.Equal(t, crmlead.OwnerKeys{Mobile: ownerMobile, Email: ownerEmail}, l.PendingOwner())
	require.Empty(t, l.PullEvents(), "a wait records nothing: it is the lead's own note")

	bad := imported(t, crmlead.Profile{ContactName: "X"})
	require.ErrorIs(t, bad.AwaitOwner(crmlead.OwnerKeys{Mobile: "98290"}), crmlead.ErrInvalid)
	require.ErrorIs(t, bad.AwaitOwner(crmlead.OwnerKeys{Email: "not-an-address"}), crmlead.ErrInvalid)
	require.ErrorIs(t, bad.AwaitOwner(crmlead.OwnerKeys{Email: "Rep@Owner.test"}), crmlead.ErrInvalid, "a key is stored as the directory answers it: lower case")

	owned := imported(t, crmlead.Profile{ContactName: "X"})
	require.NoError(t, owned.Assign(ids.NewV7().String(), ids.NewV7().String(), "", importNow))
	require.ErrorIs(t, owned.AwaitOwner(crmlead.OwnerKeys{Mobile: ownerMobile}), crmlead.ErrInvalid, "an owned customer waits on nobody")

	hand, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String()), crmlead.Profile{ContactName: "Pool", PhoneE164: "+919876543210"}, "", importNow)
	require.NoError(t, err)
	require.ErrorIs(t, hand.AwaitOwner(crmlead.OwnerKeys{Mobile: ownerMobile}), crmlead.ErrInvalid, "only an imported customer waits on an owner")
}

func TestClaimOwner(t *testing.T) {
	t.Parallel()
	member, batch := ids.NewV7().String(), ids.NewV7().String()

	t.Run("the member holding the waited mobile is assigned by the importer", func(t *testing.T) {
		t.Parallel()
		l := waiting(t, crmlead.OwnerKeys{Mobile: ownerMobile, Email: ownerEmail})
		ok, err := l.ClaimOwner(crmlead.OwnerKeys{Mobile: ownerMobile}, member, batch, importNow)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, member, l.AssigneeMembershipID())
		require.Equal(t, crmlead.OwnerKeys{}, l.PendingOwner(), "the claim clears both keys")
		require.NotContains(t, completeness.Fields(l.MissingFields()), crmlead.FieldOwner)
		evs := l.PullEvents()
		require.Len(t, evs, 1)
		a := evs[0].(crmlead.AssignedEvent)
		require.Equal(t, l.CreatedByMembershipID(), a.AssignedByMembershipID)
		require.Equal(t, crmlead.ReasonImportOwner, a.Reason)
		require.Equal(t, batch, a.BatchID)
	})
	t.Run("the waited email claims it too", func(t *testing.T) {
		t.Parallel()
		l := waiting(t, crmlead.OwnerKeys{Email: ownerEmail})
		ok, err := l.ClaimOwner(crmlead.OwnerKeys{Email: ownerEmail}, member, batch, importNow)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, member, l.AssigneeMembershipID())
	})
	t.Run("another key claims nothing", func(t *testing.T) {
		t.Parallel()
		l := waiting(t, crmlead.OwnerKeys{Mobile: ownerMobile})
		ok, err := l.ClaimOwner(crmlead.OwnerKeys{Mobile: "+919829054321", Email: ownerEmail}, member, batch, importNow)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, l.AssigneeMembershipID())
		require.Equal(t, ownerMobile, l.PendingOwner().Mobile)
	})
	t.Run("a staff import is assigned by the operator", func(t *testing.T) {
		t.Parallel()
		op := uuid.New()
		l, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String()), crmlead.Profile{ContactName: "X"}, anOrigin(), "", op, importNow)
		require.NoError(t, err)
		l.PullEvents()
		require.NoError(t, l.AwaitOwner(crmlead.OwnerKeys{Mobile: ownerMobile}))
		_, err = l.ClaimOwner(crmlead.OwnerKeys{Mobile: ownerMobile}, member, batch, importNow)
		require.NoError(t, err)
		a := l.PullEvents()[0].(crmlead.AssignedEvent)
		require.Equal(t, op.String(), a.ActOperatorID)
		require.Empty(t, a.AssignedByMembershipID)
	})
	t.Run("a hand assignment ends the wait: a later claim changes nothing", func(t *testing.T) {
		t.Parallel()
		l := waiting(t, crmlead.OwnerKeys{Mobile: ownerMobile})
		hand := ids.NewV7().String()
		require.NoError(t, l.Assign(hand, ids.NewV7().String(), "", importNow))
		require.Equal(t, crmlead.OwnerKeys{}, l.PendingOwner())
		l.PullEvents()
		ok, err := l.ClaimOwner(crmlead.OwnerKeys{Mobile: ownerMobile}, member, batch, importNow)
		require.NoError(t, err)
		require.False(t, ok)
		require.Equal(t, hand, l.AssigneeMembershipID())
	})
	t.Run("an owned customer that still names a key only drops it", func(t *testing.T) {
		t.Parallel()
		hand := ids.NewV7().String()
		l := crmlead.UnmarshalFromDB(crmlead.Snapshot{ID: crmlead.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()),
			Stage: crmlead.StageConverted, AssigneeMembershipID: hand, CreatedByMembershipID: ids.NewV7().String(),
			PendingOwner: crmlead.OwnerKeys{Mobile: ownerMobile}})
		ok, err := l.ClaimOwner(crmlead.OwnerKeys{Mobile: ownerMobile}, member, batch, importNow)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, hand, l.AssigneeMembershipID())
		require.Equal(t, crmlead.OwnerKeys{}, l.PendingOwner())
		require.Empty(t, l.PullEvents())
	})
}
