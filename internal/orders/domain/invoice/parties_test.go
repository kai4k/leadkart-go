package invoice_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// Free units ship from batches like billed ones.
func TestAssignBatchesCoversFreeUnits(t *testing.T) {
	t.Parallel()
	items := []quotation.LineItem{{ProductID: "p", Quantity: 10, FreeQuantity: 1}}
	got, err := invoice.AssignBatches(items, map[string][]quotation.LineBatch{"p": {{Quantity: 11}}})
	if err != nil || len(got[0].Batches) != 1 || got[0].Batches[0].Quantity != 11 {
		t.Fatalf("batches = %+v, %v", got, err)
	}
	if _, err := invoice.AssignBatches(items, map[string][]quotation.LineBatch{"p": {{Quantity: 10}}}); err == nil {
		t.Fatal("billed units alone must not cover the line")
	}
}
