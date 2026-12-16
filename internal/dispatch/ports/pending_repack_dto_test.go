package ports

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
)

// Task 8 re-review 2: a pack recorded on a dispatching note (applied if the attempt fails, kept as a record if it
// succeeds) is readable on the note: pending_repack with its moment and details; absent when none.
func TestConsignmentNoteDto_ShowsAPendingRepack(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	eta := at.Add(72 * time.Hour)
	dto := consignmentNoteToDto(query.ConsignmentNoteView{PendingRepack: &query.PendingRepackView{
		PackedAt: at, CarrierName: "Delhivery", BoxCount: 3, WeightGrams: 4200, ExpectedDeliveryAt: &eta}})
	require.Equal(t, &PendingRepackDto{PackedAt: at, CarrierName: "Delhivery", BoxCount: 3, WeightGrams: 4200, ExpectedDeliveryAt: &eta}, dto.PendingRepack)
	require.Nil(t, consignmentNoteToDto(query.ConsignmentNoteView{}).PendingRepack)
}
