package query

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func TestBatchRows(t *testing.T) {
	t.Parallel()
	items := []quotation.LineItem{{ProductID: "p", Batches: []quotation.LineBatch{{BatchID: "a", Quantity: 6}, {BatchID: "b", Quantity: 4}}}}
	kind := string(invoicenumber.KindInvoice)
	docs := []*ReportSaleDoc{
		{Kind: kind, Items: items},
		{Kind: kind, Cancelled: true, Items: items},
		{Kind: "credit_note", Items: items, Credits: []creditnote.Line{
			{Line: 0, Returns: []creditnote.Return{{BatchID: "b", Qty: 3}}},
			{Line: 9, Returns: []creditnote.Return{{BatchID: "a", Qty: 1}}},
		}},
	}
	rows := batchRows(docs, 0)
	if len(rows) != 3 || rows[0].Quantity != 6 || rows[1].Quantity != 4 || rows[2].BatchID != "b" || rows[2].Returned != 3 {
		t.Fatalf("batch rows = %+v", rows)
	}
}
