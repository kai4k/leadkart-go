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
	require.IsType(t, debitnote.Recorded{}, d.PullEvents()[0], "a goods return waits for Inventory")
	require.NoError(t, d.Issue(now))
	require.Equal(t, debitnote.Issued{NoteID: d.ID(), TenantID: d.TenantID(), SupplierID: d.SupplierID(), At: now}, d.PullEvents()[0])
	require.NoError(t, d.RecordCreditNote(creditNote("CN/22"), now))
	evs := d.PullEvents()
	require.Len(t, evs, 1)
	require.Equal(t, debitnote.CreditNoteRecorded{NoteID: d.ID(), TenantID: d.TenantID(), SupplierID: d.SupplierID(), At: now}, evs[0])

	f, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	f.PullEvents()
	require.NoError(t, f.Fail(debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: f.Lines()[0].BatchID}, now))
	require.IsType(t, debitnote.Failed{}, f.PullEvents()[0])
}
