package sources_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
)

type salesRecords struct {
	invoice query.InvoiceFacts
	receipt query.ReceiptFacts
	slip    query.PackingSlipFacts
	seen    *query.SalesQuery
	err     error
}

func (r salesRecords) Invoice(_ context.Context, q query.SalesQuery) (query.InvoiceFacts, error) {
	if r.seen != nil {
		*r.seen = q
	}
	return r.invoice, r.err
}

func (r salesRecords) CreditNote(context.Context, query.SalesQuery) (query.CreditNoteFacts, error) {
	return query.CreditNoteFacts{}, r.err
}

func (r salesRecords) Receipt(context.Context, query.SalesQuery) (query.ReceiptFacts, error) {
	return r.receipt, r.err
}

func (r salesRecords) PackingSlip(context.Context, query.SalesQuery) (query.PackingSlipFacts, error) {
	return r.slip, r.err
}

func TestInvoiceSource_PrintsTheSellerSnapshotAndAsksInScope(t *testing.T) {
	t.Parallel()
	var seen query.SalesQuery
	var asked string
	facts := query.InvoiceFacts{
		Number: "INV-1", Date: day, PlaceOfSupply: "02", UPIID: "acme@hdfc", ShowUPIQR: true,
		Seller:           query.SellerFacts{Company: query.CompanyFacts{LegalName: "Name At Issue"}},
		Totals:           query.TotalsFacts{GrandTotalPaise: 11200},
		OutstandingPaise: 5000,
	}
	src := sources.Invoice{
		Sales:       salesRecords{invoice: facts, seen: &seen},
		Letterheads: sources.NewLetterheads(records{}, stored{}),
		QR: func(_, _ string, paise int64, note string) ([]byte, error) {
			asked = note
			assert.EqualValues(t, 5000, paise, "a part-paid invoice asks only for what is still due")
			return []byte("qr"), nil
		},
	}
	scope := leadscope.Resolve(leadscope.Input{All: true}, nil)

	doc, err := src.Load(t.Context(), printdoc.LoadQuery{TenantID: "t", SourceID: "i", Scope: scope})

	require.NoError(t, err)
	data, ok := doc.(*sources.InvoiceData)
	require.True(t, ok)
	assert.Equal(t, "Name At Issue", data.Letterhead.LegalName)
	assert.Equal(t, "INV-1", asked)
	assert.Equal(t, scope, seen.Scope)
	assert.Equal(t, "Ship to", data.ShipTo.Title)
	assert.Equal(t, []byte("qr"), data.Payment.UPIQR)
	assert.NotEmpty(t, data.AmountInWords)
}

func TestInvoiceSource_NothingDueCarriesNoQR(t *testing.T) {
	t.Parallel()
	paid := query.InvoiceFacts{Number: "INV-1", Date: day, UPIID: "acme@hdfc", ShowUPIQR: true}
	cancelled := paid
	cancelled.OutstandingPaise, cancelled.Cancelled = 100, true

	for name, facts := range map[string]query.InvoiceFacts{"paid": paid, "cancelled": cancelled} {
		src := sources.Invoice{Sales: salesRecords{invoice: facts}, Letterheads: sources.NewLetterheads(records{}, stored{})}
		doc, err := src.Load(t.Context(), printdoc.LoadQuery{})
		require.NoError(t, err, name)
		assert.Empty(t, doc.Head().Payment.UPIQR, name)
		assert.Equal(t, facts.Cancelled, doc.Head().Cancelled, name)
	}
}

func TestSalesSources_AnUnreachableOrUnbilledRecordSaysSo(t *testing.T) {
	t.Parallel()
	head := sources.NewLetterheads(records{}, stored{})
	for _, want := range []struct{ read, loaded error }{
		{query.ErrFactsNotFound, printdoc.ErrSourceNotFound},
		{query.ErrFactsNotReady, printdoc.ErrSourceNotReady},
	} {
		r := salesRecords{err: want.read}
		for _, src := range []printdoc.Loader{
			sources.Invoice{Sales: r, Letterheads: head}, sources.CreditNote{Sales: r, Letterheads: head},
			sources.Receipt{Sales: r, Letterheads: head}, sources.PackingSlip{Sales: r, Letterheads: head},
		} {
			_, err := src.Load(t.Context(), printdoc.LoadQuery{})
			assert.ErrorIs(t, err, want.loaded)
		}
	}
}

// A slip travels with the goods and its link can reach a carrier: it carries no price.
func TestPackingSlipSource_CarriesNoPrices(t *testing.T) {
	t.Parallel()
	facts := query.PackingSlipFacts{OrderNumber: "SO-1", Date: day, Lines: []query.LineFacts{{
		No: 1, Description: "Tab", Quantity: 10, UnitMRPPaise: 900, RatePaise: 700, TaxablePaise: 7000, AmountPaise: 7840,
		Batches: []query.BatchFacts{{Number: "B1", ExpiryMonth: "2027-01", MRPPaise: 900, Quantity: 10}},
	}}}
	src := sources.PackingSlip{Sales: salesRecords{slip: facts}, Letterheads: sources.NewLetterheads(records{}, stored{})}

	doc, err := src.Load(t.Context(), printdoc.LoadQuery{})

	require.NoError(t, err)
	body, err := json.Marshal(doc)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"B1"`)
	assert.NotContains(t, string(body), "_paise")
	assert.NotContains(t, string(body), "_bps")
}
