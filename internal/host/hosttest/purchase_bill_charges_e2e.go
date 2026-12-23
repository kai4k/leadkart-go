//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// discountedBill is an inter-state bill of 40 units at 50.00 less 10% trade discount (1,800.00), freight
// 100.00 at 18%, insurance 25.00 without GST and TCS 2.00: IGST 90.00 + 18.00, total 2,035.00.
func (r PurchaseRig) DiscountedBill(t *testing.T) purchaseports.BillRequest {
	t.Helper()
	st, out := r.Post(t, "/goods-receipts", r.Receipt(r.PlacedOrder(t), 60, 0, 0))
	if st != http.StatusCreated {
		t.Fatalf("post receipt: %d %v", st, out)
	}
	grn, _ := out["id"].(string)
	r.WaitStatus(t, "/goods-receipts/"+grn, "received")
	total := int64(203500)
	return purchaseports.BillRequest{SupplierID: r.SupplierID, InvoiceNo: "INV/0042", BillDate: PurchaseToday(), InvoiceTotalPaise: &total,
		Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: 40, TradeDiscountBps: 1000}},
		Charges: []purchaseports.BillChargeRequest{
			{Kind: "freight", AmountPaise: 10000, GSTRateBps: IntPtr(1800)},
			{Kind: "insurance", AmountPaise: 2500},
		},
		TCSPaise: 200}
}
