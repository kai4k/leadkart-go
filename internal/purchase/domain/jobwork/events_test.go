package jobwork_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
)

func TestJobWork_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	c := challan(t)
	require.IsType(t, jobwork.Sent{}, c.PullEvents()[0])
	require.NoError(t, c.ReceiveBack(jobwork.ReceiptInput{ReceivedOn: now, Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 10}}}, now))
	evs := c.PullEvents()
	require.Len(t, evs, 1)
	require.IsType(t, jobwork.Received{}, evs[0])
}
