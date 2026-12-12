package debitnote_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

func TestDebitNote_StepsRecordTheirFact(t *testing.T) {
	t.Parallel()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	require.IsType(t, debitnote.Issued{}, d.PullEvents()[0])
	require.NoError(t, d.RecordCreditNote("CN/22", now))
	evs := d.PullEvents()
	require.Len(t, evs, 1)
	require.IsType(t, debitnote.CreditNoteRecorded{}, evs[0])
}
