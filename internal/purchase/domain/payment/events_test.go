package payment_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

func TestPayment_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	p, err := payment.New(input(100000, alloc(20000)))
	require.NoError(t, err)
	evs := p.PullEvents()
	require.Len(t, evs, 1)
	require.Equal(t, int64(100000), evs[0].(payment.Recorded).AmountPaise)
	require.NoError(t, p.ApplyAdvance([]payment.Allocation{alloc(50000)}, now))
	evs = p.PullEvents()
	require.Len(t, evs, 1)
	require.Equal(t, int64(50000), evs[0].(payment.AdvanceApplied).AmountPaise)
}
