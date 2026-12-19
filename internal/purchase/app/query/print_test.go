package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

func TestNumberAndDay_OfThePrintedPurchaseDocuments(t *testing.T) {
	t.Parallel()
	// 20:00 UTC on 17 December is already 18 December at the company.
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)

	assert.Equal(t, "PO-0042", query.PurchaseOrderNumber(42))
	assert.Equal(t, "DN-0007", query.DebitNoteNumber(7))
	assert.Equal(t, "JW-0003", query.ChallanNumber(3))
	require.Equal(t, "2026-12-18", query.PrintDay(at).Format(time.DateOnly))
}
