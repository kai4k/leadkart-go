package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

const (
	importA = "11111111-1111-4111-8111-1111111111aa"
	importB = "22222222-2222-4222-8222-2222222222bb"
)

type importDocs struct {
	docs []settlement.ImportDocument
	err  error
}

func (f importDocs) ImportDocuments(context.Context, tenancy.ID, string) ([]settlement.ImportDocument, error) {
	return f.docs, f.err
}

func (f importDocs) ImportPartyDocuments(context.Context, tenancy.ID, string, string) ([]settlement.ImportDocument, error) {
	return f.docs, f.err
}

func idate(s string) time.Time { return d(s) }

func previewHandler(docs importDocs) query.ImportCreditPreviewHandler {
	dir := &directoryFake{contacts: map[string]leadcontact.Contact{importA: {Name: "Gupta Medical"}, importB: {Name: "Shah Pharma"}}}
	return query.NewImportCreditPreviewHandler(docs, func(context.Context, tenancy.ID) (time.Time, error) { return idate("2026-06-01"), nil }, query.WithCustomers(dir))
}

func TestImportCreditPreview_ProposesPerParty(t *testing.T) {
	t.Parallel()
	docs := importDocs{docs: []settlement.ImportDocument{
		{PartyID: importA, ID: "c1", Number: "OA-1", BillDate: idate("2026-01-01"), DueOn: idate("2026-01-01"), OutstandingPaise: -1000},
		{PartyID: importA, ID: "b1", Number: "B-1", MayTakeCredit: true, BillDate: idate("2026-01-02"), DueOn: idate("2026-02-01"), OutstandingPaise: 600},
		{PartyID: importA, ID: "b2", Number: "B-2", MayTakeCredit: true, BillDate: idate("2026-01-03"), DueOn: idate("2026-03-01"), OutstandingPaise: 800},
		{PartyID: importB, ID: "c2", Number: "OA-2", BillDate: idate("2026-01-01"), OutstandingPaise: -300},
		{PartyID: importB, ID: "b3", Number: "B-3", MayTakeCredit: true, BillDate: idate("2026-01-02"), DueOn: idate("2026-02-01"), OutstandingPaise: 500},
	}}
	got, err := previewHandler(docs).Handle(t.Context(), query.ImportCreditPreviewQuery{TenantID: tenancy.ID(scopeTenant), ImportID: importA})
	require.NoError(t, err)
	require.NotEmpty(t, got.Fingerprint)
	require.Equal(t, query.PreviewTotals{Parties: 2, Credits: 2, BillsSettled: 3, AmountPaise: 1300}, got.Totals)
	require.Len(t, got.Parties, 2)
	first := got.Parties[0]
	require.Equal(t, "Gupta Medical", first.PartyName)
	require.Equal(t, int64(1000), first.AmountPaise)
	require.Equal(t, "OA-1", first.Lines[0].SourceNumber)
	require.Equal(t, "B-2", first.Lines[1].TargetNumber)
	require.Equal(t, idate("2026-03-01"), first.Lines[1].TargetDueOn)
}

func TestImportCreditPreview_CreditWithoutBillsStaysLeft(t *testing.T) {
	t.Parallel()
	docs := importDocs{docs: []settlement.ImportDocument{{PartyID: importA, ID: "c1", BillDate: idate("2026-01-01"), OutstandingPaise: -700}}}
	got, err := previewHandler(docs).Handle(t.Context(), query.ImportCreditPreviewQuery{TenantID: tenancy.ID(scopeTenant), ImportID: importA})
	require.NoError(t, err)
	require.Empty(t, got.Parties)
	require.Equal(t, int64(700), got.Totals.CreditLeftPaise)
	require.Zero(t, got.Totals.Parties)
}

func TestImportCreditPreview_UnknownImport(t *testing.T) {
	t.Parallel()
	_, err := previewHandler(importDocs{err: settlement.ErrImportNotFound}).Handle(t.Context(),
		query.ImportCreditPreviewQuery{TenantID: tenancy.ID(scopeTenant), ImportID: importA})
	require.ErrorIs(t, err, settlement.ErrImportNotFound)
}

// A caller with a lead scope sees only its customers' lines, totals and fingerprint.
func TestImportCreditPreview_OnlyTheCallersLeads(t *testing.T) {
	t.Parallel()
	docs := importDocs{docs: []settlement.ImportDocument{
		{PartyID: importA, ID: "c1", BillDate: idate("2026-01-01"), OutstandingPaise: -100},
		{PartyID: importA, ID: "b1", Number: "B-1", MayTakeCredit: true, BillDate: idate("2026-01-02"), DueOn: idate("2026-02-01"), OutstandingPaise: 100},
		{PartyID: importB, ID: "c2", BillDate: idate("2026-01-01"), OutstandingPaise: -50},
		{PartyID: importB, ID: "b3", Number: "B-3", MayTakeCredit: true, BillDate: idate("2026-01-02"), DueOn: idate("2026-02-01"), OutstandingPaise: 50},
	}}
	h := previewHandler(docs)
	all, err := h.Handle(t.Context(), query.ImportCreditPreviewQuery{TenantID: tenancy.ID(scopeTenant), ImportID: importA})
	require.NoError(t, err)
	mine, err := h.Handle(t.Context(), query.ImportCreditPreviewQuery{TenantID: tenancy.ID(scopeTenant), ImportID: importA, LeadIDs: []string{importA}, RestrictLeads: true})
	require.NoError(t, err)
	require.Len(t, mine.Parties, 1)
	require.Equal(t, importA, mine.Parties[0].PartyID)
	require.Equal(t, int64(100), mine.Totals.AmountPaise)
	require.NotEqual(t, all.Fingerprint, mine.Fingerprint)
	none, err := h.Handle(t.Context(), query.ImportCreditPreviewQuery{TenantID: tenancy.ID(scopeTenant), ImportID: importA, RestrictLeads: true})
	require.NoError(t, err)
	require.Empty(t, none.Parties)
}

// A document dated after the company's business day is left out of the proposal and its credit counts as left.
func TestImportCreditPreview_ADocumentAfterTheBusinessDayIsLeftOut(t *testing.T) {
	t.Parallel()
	docs := importDocs{docs: []settlement.ImportDocument{
		{PartyID: importA, ID: "c1", Number: "OA-1", BillDate: idate("2026-01-01"), OutstandingPaise: -1000},
		{PartyID: importA, ID: "b1", Number: "B-1", MayTakeCredit: true, BillDate: idate("2026-06-02"), DueOn: idate("2026-07-01"), OutstandingPaise: 600},
	}}
	got, err := previewHandler(docs).Handle(t.Context(), query.ImportCreditPreviewQuery{TenantID: tenancy.ID(scopeTenant), ImportID: importA})
	require.NoError(t, err)
	require.Empty(t, got.Parties)
	require.Equal(t, query.PreviewTotals{CreditLeftPaise: 1000}, got.Totals)
}
