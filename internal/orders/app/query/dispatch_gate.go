package query

import "github.com/leadkart/leadkart-go/internal/common/commercepolicy"

// AdvanceView is the advance of an order: what the company's rule asks, what the order's token money still pays, and
// whether that lets it go on. Before the confirm Required is the live rule's; after it, the sum the order was confirmed
// against.
type AdvanceView struct {
	Mode                     string
	RequiredPaise, PaidPaise int64
	Met, Waived              bool
}

// GateAnswer is the company's dispatch rule judged on an order's money: NeededPaise is what the rule asks (the advance,
// or what the invoice still owes) and CountedPaise what counts toward it (cheques in hand only where the company says
// so). ChequesInHandPaise is the order's share of its uncleared cheques, counted or not.
type GateAnswer struct {
	Rule                                          string
	Met                                           bool
	NeededPaise, CountedPaise, ChequesInHandPaise int64
}

// DispatchGate judges the company's dispatch rule on in. A full-payment rule is not met while the invoice's receivable is not open yet.
func (in GateFacts) DispatchGate() GateAnswer {
	rule := in.Payment.DispatchGate
	a := GateAnswer{Rule: rule, ChequesInHandPaise: in.ChequesInHandPaise}
	var cheques int64
	if in.Payment.ChequeInHandMeetsGate {
		cheques = in.ChequesInHandPaise
	}
	switch rule {
	case commercepolicy.DispatchGateAdvanceMet:
		// money on the invoice by any route counts: the token is part of it once invoiced, so take the larger, never the sum
		a.NeededPaise, a.CountedPaise = in.AdvanceRequiredPaise, max(in.AdvancePaidPaise, in.InvoicePaidPaise)+cheques
		a.Met = in.Waived || a.CountedPaise >= a.NeededPaise
	case commercepolicy.DispatchGateFullPay:
		a.CountedPaise = cheques
		if in.OutstandingPaise != nil {
			a.NeededPaise = max(*in.OutstandingPaise, 0)
			a.Met = *in.OutstandingPaise-cheques <= 0
		}
	default:
		a.Met = true
	}
	return a
}
