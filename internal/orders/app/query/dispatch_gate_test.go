package query_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

func TestDispatchGate(t *testing.T) {
	t.Parallel()
	owed := func(v int64) *int64 { return &v }
	const none, advance, full = commercepolicy.DispatchGateNone, commercepolicy.DispatchGateAdvanceMet, commercepolicy.DispatchGateFullPay
	for _, c := range []struct {
		name            string
		rule            string
		cheques         bool
		in              query.GateFacts
		met             bool
		needed, counted int64
	}{
		{"none never holds goods", none, false, query.GateFacts{AdvanceRequiredPaise: 500, OutstandingPaise: owed(900)}, true, 0, 0},
		{"advance paid", advance, false, query.GateFacts{AdvanceRequiredPaise: 500, AdvancePaidPaise: 500}, true, 500, 500},
		{"advance short", advance, false, query.GateFacts{AdvanceRequiredPaise: 500, AdvancePaidPaise: 499, ChequesInHandPaise: 1}, false, 500, 499},
		{"a cheque makes up the advance", advance, true, query.GateFacts{AdvanceRequiredPaise: 500, AdvancePaidPaise: 499, ChequesInHandPaise: 1}, true, 500, 500},
		{"a waived advance passes", advance, false, query.GateFacts{AdvanceRequiredPaise: 500, Waived: true}, true, 500, 0},
		{"token withdrawn, invoice paid in full", advance, false, query.GateFacts{AdvanceRequiredPaise: 500, InvoicePaidPaise: 900, OutstandingPaise: owed(0)}, true, 500, 900},
		{"other receipts meet the advance", advance, false, query.GateFacts{AdvanceRequiredPaise: 500, InvoicePaidPaise: 500, OutstandingPaise: owed(400)}, true, 500, 500},
		{"the token is part of the invoice money, not on top of it", advance, false, query.GateFacts{AdvanceRequiredPaise: 500, AdvancePaidPaise: 300, InvoicePaidPaise: 300}, false, 500, 300},
		{"paid in full", full, false, query.GateFacts{OutstandingPaise: owed(0)}, true, 0, 0},
		{"overpaid", full, false, query.GateFacts{OutstandingPaise: owed(-10)}, true, -10, 0},
		{"still owed", full, false, query.GateFacts{OutstandingPaise: owed(300), ChequesInHandPaise: 300}, false, 300, 0},
		{"a cheque in hand covers what is owed", full, true, query.GateFacts{OutstandingPaise: owed(300), ChequesInHandPaise: 300}, true, 300, 300},
		{"a waiver of the advance does not pay the invoice", full, false, query.GateFacts{OutstandingPaise: owed(300), Waived: true}, false, 300, 0},
		{"the invoice's money is not booked yet", full, true, query.GateFacts{ChequesInHandPaise: 300}, false, 0, 300},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.in.Payment = commercepolicy.Payment{DispatchGate: c.rule, ChequeInHandMeetsGate: c.cheques}
			got := c.in.DispatchGate()
			require.Equal(t, query.GateAnswer{
				Rule: c.rule, Met: c.met, NeededPaise: max(c.needed, 0), CountedPaise: c.counted, ChequesInHandPaise: c.in.ChequesInHandPaise,
			}, got)
		})
	}
}
