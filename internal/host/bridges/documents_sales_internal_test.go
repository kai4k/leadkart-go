package bridges

import (
	"testing"

	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

func TestInvoiceStanding(t *testing.T) {
	t.Parallel()
	v := &ordersquery.InvoiceView{GrandTotalPaise: 1000}
	if due, cancelled := invoiceStanding(v, nil); due != 1000 || cancelled {
		t.Errorf("no receivable yet = %d, %v; want 1000, false", due, cancelled)
	}
	if due, _ := invoiceStanding(v, &ordersquery.OrderReceivableView{OutstandingPaise: 400}); due != 400 {
		t.Errorf("part paid due = %d, want 400", due)
	}
	v.CreditNotes = []ordersquery.CreditNoteView{{Kind: string(invoicenumber.KindCancellationNote)}}
	if _, cancelled := invoiceStanding(v, nil); !cancelled {
		t.Error("an invoice with a cancellation note must read as cancelled")
	}
}
