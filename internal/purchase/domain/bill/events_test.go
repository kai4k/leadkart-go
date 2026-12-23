package bill_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

func TestBill_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	posted, err := bill.New(input(inState, 525000, line(5000, 5000)))
	require.NoError(t, err)
	require.Equal(t, bill.Posted{BillID: posted.ID(), TenantID: posted.TenantID(), SupplierID: posted.SupplierID(), At: now}, posted.PullEvents()[0])

	require.NoError(t, posted.ApplyDebit(25000, now))
	require.Equal(t, bill.Debited{BillID: posted.ID(), TenantID: posted.TenantID(), SupplierID: posted.SupplierID(), At: now}, posted.PullEvents()[0])
	require.NoError(t, posted.ApplyPayment(100000, now))
	require.Equal(t, bill.Paid{BillID: posted.ID(), TenantID: posted.TenantID(), SupplierID: posted.SupplierID(), At: now}, posted.PullEvents()[0])

	in := input(inState, 546000, line(5200, 5000))
	held, err := bill.New(in)
	require.NoError(t, err)
	held.PullEvents()
	require.NoError(t, held.AcceptVariance(memberid.ID(ids.NewV7().String()), now))
	require.Equal(t, bill.VarianceAccepted{BillID: held.ID(), TenantID: held.TenantID(), SupplierID: held.SupplierID(), At: now}, held.PullEvents()[0])
}
