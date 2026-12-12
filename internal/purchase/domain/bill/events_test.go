package bill_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

func TestBill_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	posted, err := bill.New(input(inState, 525000, line(5000, 5000)))
	require.NoError(t, err)
	require.IsType(t, bill.Posted{}, posted.PullEvents()[0])

	require.NoError(t, posted.ApplyDebit(25000, now))
	require.IsType(t, bill.Debited{}, posted.PullEvents()[0])
	require.NoError(t, posted.ApplyPayment(100000, now))
	require.IsType(t, bill.Paid{}, posted.PullEvents()[0])

	in := input(inState, 546000, line(5200, 5000))
	held, err := bill.New(in)
	require.NoError(t, err)
	held.PullEvents()
	require.NoError(t, held.AcceptVariance(membership.ID(ids.NewV7().String()), now))
	require.IsType(t, bill.VarianceAccepted{}, held.PullEvents()[0])
}
