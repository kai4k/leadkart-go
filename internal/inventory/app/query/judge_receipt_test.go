package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

// receiptFactsFake answers one prepared facts value per line, in line order.
type receiptFactsFake struct {
	facts []receiving.LineFacts
	asked []receiving.ReceiptLine
	err   error
}

func (f *receiptFactsFake) ReceiptFacts(_ context.Context, _ tenant.ID, lines []receiving.ReceiptLine) ([]receiving.LineFacts, error) {
	f.asked = lines
	return f.facts, f.err
}

func receiptLineOf(no int, number string) receiving.ReceiptLine {
	return receiving.ReceiptLine{
		LineNo: no, ProductID: product.ID(ids.NewV7().String()), BatchNumber: number,
		ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC),
		ManufacturerName: "Sun Remedies", ManufacturingLicenceNumber: "ML-77", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10,
	}
}

func TestJudgeReceipt_AnswersEveryLine(t *testing.T) {
	t.Parallel()
	good, noLicence, unknown := receiptLineOf(1, "LOT-1"), receiptLineOf(2, "LOT-2"), receiptLineOf(3, "LOT-3")
	noLicence.ManufacturingLicenceNumber = ""
	active := receiving.LineFacts{ProductFound: true, ProductActive: true}
	reader := &receiptFactsFake{facts: []receiving.LineFacts{active, active, {}}}
	h := query.NewJudgeReceiptHandler(reader, policytest.Default(), func() time.Time { return fixedNow })

	got, err := h.Handle(t.Context(), query.JudgeReceiptQuery{TenantID: tenant.ID(ids.NewV7().String()), Lines: []receiving.ReceiptLine{good, noLicence, unknown}})

	require.NoError(t, err)
	require.Len(t, got, 3, "a verdict for every line, not the first refusal")
	require.Equal(t, query.LineVerdict{LineNo: 1}, got[0])
	require.Equal(t, query.LineVerdict{LineNo: 2, Code: string(stockrequest.ReasonInvalidBatch), Field: "manufacturing_licence_number", FieldCode: "required"}, got[1])
	require.Equal(t, query.LineVerdict{LineNo: 3, Code: string(stockrequest.ReasonProductNotFound)}, got[2])
	require.Len(t, reader.asked, 3)
}

func TestJudgeReceipt_AWarningIsNotARefusal(t *testing.T) {
	t.Parallel()
	l := receiptLineOf(1, "LOT-W")
	l.ExpiryDate = time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC) // inside the stop-selling window, not yet expired
	reader := &receiptFactsFake{facts: []receiving.LineFacts{{ProductFound: true, ProductActive: true}}}
	h := query.NewJudgeReceiptHandler(reader, policytest.Default(), func() time.Time { return fixedNow })

	got, err := h.Handle(t.Context(), query.JudgeReceiptQuery{TenantID: tenant.ID(ids.NewV7().String()), Lines: []receiving.ReceiptLine{l}})

	require.NoError(t, err)
	require.Empty(t, got[0].Code)
	require.Equal(t, []string{receiving.WarningPastSellableCutoff}, got[0].Warnings)
}

func TestJudgeReceipt_ANeedlessQuestionIsRefused(t *testing.T) {
	t.Parallel()
	h := query.NewJudgeReceiptHandler(&receiptFactsFake{}, policytest.Default(), func() time.Time { return fixedNow })
	_, err := h.Handle(t.Context(), query.JudgeReceiptQuery{TenantID: tenant.ID(ids.NewV7().String())})
	require.Error(t, err)
}
