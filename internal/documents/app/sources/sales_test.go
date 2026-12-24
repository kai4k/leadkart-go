package sources_test

import (
	"context"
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
		Seller: query.SellerFacts{Company: query.CompanyFacts{LegalName: "Name At Issue"}},
		Totals: query.TotalsFacts{GrandTotalPaise: 11200},
	}
	src := sources.Invoice{
		Sales:       salesRecords{invoice: facts, seen: &seen},
		Letterheads: sources.NewLetterheads(records{}, stored{}),
		QR: func(_, _ string, paise int64, note string) ([]byte, error) {
			asked = note
			assert.EqualValues(t, 11200, paise)
			return []byte("qr"), nil
		},
	}
	scope := leadscope.Resolve(leadscope.Input{All: true}, nil)

	doc, err := src.Load(t.Context(), printdoc.LoadQuery{TenantID: "t", SourceID: "i", Scope: scope})

	require.NoError(t, err)
	data, ok := doc.Data().(*sources.InvoiceData)
	require.True(t, ok)
	assert.Equal(t, "Name At Issue", data.Letterhead.LegalName)
	assert.Equal(t, "INV-1", asked)
	assert.Equal(t, scope, seen.Scope)
	assert.Equal(t, "Ship to", data.ShipTo.Title)
	assert.Equal(t, int64(1), doc.Meta().SourceVersion)
}

func TestReceiptSource_EveryPrintedChangeIsAnotherFile(t *testing.T) {
	t.Parallel()
	version := func(f query.ReceiptFacts) int64 {
		src := sources.Receipt{Sales: salesRecords{receipt: f}, Letterheads: sources.NewLetterheads(records{}, stored{})}
		doc, err := src.Load(t.Context(), printdoc.LoadQuery{})
		require.NoError(t, err)
		return doc.Meta().SourceVersion
	}
	base := query.ReceiptFacts{Number: "RCT-1", Date: day, AmountPaise: 100, OnAccountPaise: 100}
	cancelled, applied := base, base
	cancelled.Cancelled = true
	applied.OnAccountPaise, applied.Applications = 0, []query.ApplicationFacts{{Number: "INV-1", AmountPaise: 100}}

	again := base
	assert.Equal(t, version(base), version(again))
	assert.NotEqual(t, version(base), version(cancelled))
	assert.NotEqual(t, version(base), version(applied))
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
