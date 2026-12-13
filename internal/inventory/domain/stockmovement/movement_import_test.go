package stockmovement_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

func openingSpec(t *testing.T) (stockmovement.ID, stockmovement.Spec) {
	t.Helper()
	mid, bid, pid, tid, actor := freshIDs(t)
	return mid, stockmovement.Spec{
		BatchID: bid, ProductID: pid, TenantID: tid, Type: batch.MovementInbound,
		Quantity: 10, QuantityOnHandAfter: 10, Reason: "Opening stock", ActorMembershipID: actor,
	}
}

func TestNewImported_AMemberOrLeadKartStaffPostsTheOpeningStock(t *testing.T) {
	t.Parallel()
	id, spec := openingSpec(t)
	m, err := stockmovement.NewImported(id, spec, uuid.Nil, fixedNow)
	require.NoError(t, err)
	require.Equal(t, spec.ActorMembershipID, m.ActorMembershipID())
	require.Empty(t, m.PullEvents(), "the chunk event is the import's, never one per movement")

	operator := uuid.New()
	spec.ActorMembershipID = ""
	m, err = stockmovement.NewImported(id, spec, operator, fixedNow)
	require.NoError(t, err)
	require.Equal(t, operator, m.OperatorPersonID())
	require.True(t, m.ActorMembershipID().IsZero())
}

func TestNewImported_ExactlyOneAuthorAndOnlyInbound(t *testing.T) {
	t.Parallel()
	id, spec := openingSpec(t)
	_, err := stockmovement.NewImported(id, spec, uuid.New(), fixedNow)
	require.ErrorIs(t, err, stockmovement.ErrInvalid, "both authors")
	none := spec
	none.ActorMembershipID = ""
	_, err = stockmovement.NewImported(id, none, uuid.Nil, fixedNow)
	require.ErrorIs(t, err, stockmovement.ErrInvalid, "no author")
	out := spec
	out.Type, out.Quantity = batch.MovementOutbound, -1
	_, err = stockmovement.NewImported(id, out, uuid.Nil, fixedNow)
	require.ErrorIs(t, err, stockmovement.ErrInvalid, "an opening stock is inbound")
}

func TestNew_StillNeedsAMember(t *testing.T) {
	t.Parallel()
	id, spec := openingSpec(t)
	spec.ActorMembershipID = ""
	_, err := stockmovement.New(id, spec, fixedNow)
	require.ErrorIs(t, err, stockmovement.ErrInvalid)
}
