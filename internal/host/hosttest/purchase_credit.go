//go:build integration

package hosttest

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/google/uuid"

	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// creditBills books 60 units in against an order and enters one bill per qty (50.00 a unit + 5% IGST, dated
// today); it returns the receipt and the bills.
func (r PurchaseRig) CreditBills(t *testing.T, qtys ...int64) (grn string, bills []string) {
	t.Helper()
	st, out := r.Post(t, "/goods-receipts", r.Receipt(r.PlacedOrder(t), 60, 6, 0))
	if st != http.StatusCreated {
		t.Fatalf("receipt: %d %v", st, out)
	}
	grn, _ = out["id"].(string)
	r.WaitStatus(t, "/goods-receipts/"+grn, "received")
	for i, q := range qtys {
		total := q * 5250
		st, out := r.Post(t, "/bills", purchaseports.BillRequest{SupplierID: r.SupplierID, InvoiceNo: "CR/" + strconv.Itoa(i+1),
			BillDate: PurchaseToday(), InvoiceTotalPaise: &total,
			Lines: []purchaseports.BillLineRequest{{GRNID: grn, GRNLineNo: 1, Qty: q}}})
		if st != http.StatusCreated {
			t.Fatalf("bill %d: %d %v", i+1, st, out)
		}
		id, _ := out["id"].(string)
		bills = append(bills, id)
	}
	return grn, bills
}

// pay records a payment of amount today with the applications; it returns the payment.
func (r PurchaseRig) Pay(t *testing.T, amount int64, apps ...purchaseports.ApplicationLineDto) string {
	t.Helper()
	st, out := r.Post(t, "/payments", purchaseports.PaymentRequest{SupplierID: r.SupplierID, AmountPaise: amount, Method: "neft",
		Reference: "UTR-" + uuid.NewString()[:8], PaidOn: PurchaseToday(), Applications: apps})
	if st != http.StatusCreated {
		t.Fatalf("pay %d: %d %v", amount, st, out)
	}
	id, _ := out["id"].(string)
	return id
}

func ToBill(id string, amount int64) purchaseports.ApplicationLineDto {
	return purchaseports.ApplicationLineDto{TargetKind: "bill", TargetID: id, AmountPaise: amount}
}

// num reads a number member of a body.
func Num(body map[string]any, key string) float64 {
	v, _ := body[key].(float64)
	return v
}
