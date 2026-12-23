package payment_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

func TestPayment_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	p, err := payment.New(input(100000, 20000))
	require.NoError(t, err)
	evs := p.PullEvents()
	require.Len(t, evs, 1)
	rec, ok := evs[0].(payment.Recorded)
	require.True(t, ok)
	require.Equal(t, int64(100000), rec.AmountPaise)
	require.NoError(t, p.RestoreCredit(20000, now))
	require.NoError(t, p.Cancel("duplicate", creditapplication.Author{MembershipID: memberid.ID(ids.NewV7().String())}, now))
	evs = p.PullEvents()
	require.Len(t, evs, 1)
	require.Equal(t, payment.Cancelled{PaymentID: p.ID(), TenantID: p.TenantID(), SupplierID: p.SupplierID(), AmountPaise: 100000, Reason: "duplicate", At: now}, evs[0])
}
