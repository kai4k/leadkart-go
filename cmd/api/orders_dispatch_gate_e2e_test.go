//go:build integration

package main

import (
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A company that ships only paid goods: the dispatch of an unpaid invoice fails the note with payment_gate_not_met and
// leaves the order invoiced; after the money is applied, the next attempt dispatches.
func TestE2E_DispatchWaitsForFullPayment(t *testing.T) {
	t.Parallel()
	// arch-test:no-timeout-needed — every wait is bounded by waitFor.
	r := newTxRig(t, "paygate")
	storeOrdersPolicy(t, r.f, r.tid, func(p *commercepolicy.Policy) { p.Payment.DispatchGate = commercepolicy.DispatchGateFullPay })
	o, _, _ := r.oneLine(t, "SG-PAY", 20)
	waitForReceivableOpen(t, r.f, r.tok, o.orderPath)
	order := readOrder(t, r.f, r.tok, o.orderID)
	owed := receivableOf(t, r.f, r.tok, order.InvoiceID).OutstandingPaise
	if owed <= 0 {
		t.Fatalf("the invoice owes %d, want money still due", owed)
	}
	if g := order.DispatchGate; g == nil || g.Met || g.NeededPaise != owed {
		t.Fatalf("the order's gate %+v, want not met, needing %d", g, owed)
	}

	r.dispatched(t, o.noteID, "BDX-UNPAID")
	n := r.waitNote(t, o.noteID, "dispatch_failed")
	if n.DispatchFailure == nil || n.DispatchFailure.Code != "payment_gate_not_met" {
		t.Fatalf("failure %+v, want payment_gate_not_met", n.DispatchFailure)
	}
	if st := r.orderState(t, o.orderID); st != "invoiced" {
		t.Fatalf("the order is %q, want invoiced, as it was", st)
	}

	recordReceipt(t, r.f, r.tok, ordersports.RecordReceiptRequest{CustomerLeadID: order.CustomerLeadID, AmountPaise: owed, Method: "upi",
		Reference: "UTR-" + uuid.NewString(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "invoice", TargetID: order.InvoiceID, AmountPaise: owed}}})
	r.dispatched(t, o.noteID, "BDX-PAID")
	r.waitNote(t, o.noteID, "dispatched")
}
