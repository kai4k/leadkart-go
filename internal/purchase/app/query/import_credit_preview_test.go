package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

const (
	supA = "11111111-1111-4111-8111-1111111111aa"
	supB = "22222222-2222-4222-8222-2222222222bb"
)

type importDocs struct {
	docs []settlement.ImportDocument
	err  error
}

func (f importDocs) ImportDocuments(context.Context, tenant.ID, string) ([]settlement.ImportDocument, error) {
	return f.docs, f.err
}

func (f importDocs) ImportPartyDocuments(context.Context, tenant.ID, string, string) ([]settlement.ImportDocument, error) {
	return f.docs, f.err
}

type suppliersNamed map[string]string

func (n suppliersNamed) SupplierNames(_ context.Context, _ tenant.ID, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		out[id] = n[id]
	}
	return out, nil
}

func pday(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func previewOf(t *testing.T, docs importDocs) (query.ImportCreditPreview, error) {
	t.Helper()
	h := query.NewImportCreditPreviewHandler(docs, suppliersNamed{supA: "Cipla Depot", supB: "Sun Traders"})
	return h.Handle(t.Context(), query.ImportCreditPreviewQuery{TenantID: tenant.ID("0190a000-0000-7000-8000-0000000000ff"), ImportID: supA, Today: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)})
}

func TestPurchaseImportCreditPreview_ProposesPerSupplier(t *testing.T) {
	t.Parallel()
	got, err := previewOf(t, importDocs{docs: []settlement.ImportDocument{
		{PartyID: supA, ID: "c1", Number: "ADV-1", BillDate: pday("2026-01-01"), OutstandingPaise: -1000},
		{PartyID: supA, ID: "b1", Number: "P-1", MayTakeCredit: true, BillDate: pday("2026-01-02"), DueOn: pday("2026-02-01"), OutstandingPaise: 600},
		{PartyID: supA, ID: "b2", Number: "P-2", MayTakeCredit: true, BillDate: pday("2026-01-03"), DueOn: pday("2026-03-01"), OutstandingPaise: 800},
		{PartyID: supB, ID: "c2", Number: "ADV-2", BillDate: pday("2026-01-01"), OutstandingPaise: -300},
		{PartyID: supB, ID: "b3", Number: "P-3", MayTakeCredit: true, BillDate: pday("2026-01-02"), DueOn: pday("2026-02-01"), OutstandingPaise: 500},
	}})
	require.NoError(t, err)
	require.NotEmpty(t, got.Fingerprint)
	require.Equal(t, query.PreviewTotals{Parties: 2, Credits: 2, BillsSettled: 3, AmountPaise: 1300}, got.Totals)
	require.Equal(t, "Cipla Depot", got.Parties[0].PartyName)
	require.Equal(t, "P-2", got.Parties[0].Lines[1].TargetNumber)
	require.Equal(t, int64(400), got.Parties[0].Lines[1].AmountPaise)
}

func TestPurchaseImportCreditPreview_CreditWithoutBillsStaysLeft(t *testing.T) {
	t.Parallel()
	got, err := previewOf(t, importDocs{docs: []settlement.ImportDocument{{PartyID: supA, ID: "c1", BillDate: pday("2026-01-01"), OutstandingPaise: -700}}})
	require.NoError(t, err)
	require.Empty(t, got.Parties)
	require.Equal(t, int64(700), got.Totals.CreditLeftPaise)
}

func TestPurchaseImportCreditPreview_UnknownImport(t *testing.T) {
	t.Parallel()
	_, err := previewOf(t, importDocs{err: settlement.ErrImportNotFound})
	require.ErrorIs(t, err, settlement.ErrImportNotFound)
}

// A document dated after the business day is left out of the proposal and its credit counts as left.
func TestPurchaseImportCreditPreview_ADocumentAfterTheBusinessDayIsLeftOut(t *testing.T) {
	t.Parallel()
	docs := []settlement.ImportDocument{
		{PartyID: supA, ID: "c1", Number: "ADV", BillDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), OutstandingPaise: -1000},
		{PartyID: supA, ID: "b1", Number: "B-1", MayTakeCredit: true, BillDate: time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC), DueOn: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), OutstandingPaise: 600},
	}
	h := query.NewImportCreditPreviewHandler(importDocs{docs: docs}, suppliersNamed{})
	got, err := h.Handle(t.Context(), query.ImportCreditPreviewQuery{TenantID: tenant.ID("0190a000-0000-7000-8000-0000000000ff"), ImportID: supA,
		Today: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	require.Empty(t, got.Parties)
	require.Equal(t, query.PreviewTotals{CreditLeftPaise: 1000}, got.Totals)
}
