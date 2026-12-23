//go:build integration

package hosttest

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/leadkart/leadkart-go/internal/purchase/purchasetest"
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

func (r PurchaseRig) ApplyFrom(kind, source string, apps ...purchaseports.ApplicationLineDto) purchaseports.CreditApplicationRequest {
	return purchaseports.CreditApplicationRequest{PartyID: r.SupplierID, SourceKind: kind, SourceID: source, Applications: apps}
}

// owed is what the bill still owes.
func (r PurchaseRig) Owed(t *testing.T, bill string) float64 {
	t.Helper()
	v, _ := r.Get(t, "/bills/"+bill)["outstanding_paise"].(float64)
	return v
}

// num reads a number member of a body.
func Num(body map[string]any, key string) float64 {
	v, _ := body[key].(float64)
	return v
}

// creditRows counts the source's applications and reversals.
func (r PurchaseRig) CreditRows(t *testing.T, source string) (applications, reversals int) {
	t.Helper()
	err := pg.NewTransactor(r.F.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(r.Reg.TenantID), func(ctx context.Context, tx pgx.Tx) (err error) {
		applications, reversals, err = purchasetest.CreditRowsOfSource(ctx, tx, tenancy.ID(r.Reg.TenantID), source)
		return err
	})
	if err != nil {
		t.Fatalf("count the applications of %s: %v", source, err)
	}
	return applications, reversals
}

// liveApplication is the one application of source to target that no reversal undoes.
func (r PurchaseRig) LiveApplication(t *testing.T, source, target string) string {
	t.Helper()
	var id string
	err := pg.NewTransactor(r.F.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(r.Reg.TenantID), func(ctx context.Context, tx pgx.Tx) (err error) {
		id, err = purchasetest.LiveApplicationOf(ctx, tx, tenancy.ID(r.Reg.TenantID), source, target)
		return err
	})
	if err != nil {
		t.Fatalf("the live application of %s to %s: %v", source, target, err)
	}
	return id
}
