//go:build integration

package ports_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A company that ships only paid goods: the dispatch of an unpaid invoice fails the note with payment_gate_not_met and
// leaves the order invoiced; after the money is applied, the next attempt dispatches.
func TestHTTP_DispatchWaitsForFullPayment(t *testing.T) {
	t.Parallel()
	// arch-test:no-timeout-needed — every wait is bounded by waitFor.
	r := hosttest.NewTxRig(t, "paygate")
	hosttest.StoreOrdersPolicy(t, r.F, r.Tid, func(p *commercepolicy.Policy) { p.Payment.DispatchGate = commercepolicy.DispatchGateFullPay })
	o, _, _ := r.OneLine(t, "SG-PAY", 20)
	hosttest.WaitForReceivableOpen(t, r.F, r.Tok, o.OrderPath)
	order := hosttest.ReadOrder(t, r.F, r.Tok, o.OrderID)
	owed := hosttest.ReceivableOf(t, r.F, r.Tok, order.InvoiceID).OutstandingPaise
	if owed <= 0 {
		t.Fatalf("the invoice owes %d, want money still due", owed)
	}
	if g := order.DispatchGate; g == nil || g.Met || g.NeededPaise != owed {
		t.Fatalf("the order's gate %+v, want not met, needing %d", g, owed)
	}

	r.Dispatched(t, o.NoteID, "BDX-UNPAID")
	n := r.WaitNote(t, o.NoteID, "dispatch_failed")
	if n.DispatchFailure == nil || n.DispatchFailure.Code != "payment_gate_not_met" {
		t.Fatalf("failure %+v, want payment_gate_not_met", n.DispatchFailure)
	}
	if st := r.OrderState(t, o.OrderID); st != "invoiced" {
		t.Fatalf("the order is %q, want invoiced, as it was", st)
	}

	hosttest.RecordReceipt(t, r.F, r.Tok, ordersports.RecordReceiptRequest{CustomerLeadID: order.CustomerLeadID, AmountPaise: owed, Method: "upi",
		Reference: "UTR-" + uuid.NewString(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "invoice", TargetID: order.InvoiceID, AmountPaise: owed}}})
	r.Dispatched(t, o.NoteID, "BDX-PAID")
	r.WaitNote(t, o.NoteID, "dispatched")
}
