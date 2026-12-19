package command_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// fakeGateFacts answers every order with the same money and rule; the zero value holds no goods.
type fakeGateFacts struct{ facts query.GateFacts }

func (f *fakeGateFacts) DispatchMet(context.Context, tenant.ID, *order.Order) (bool, error) {
	return f.facts.DispatchGate().Met, nil
}

func TestStartDispatch_TheCompanysGate(t *testing.T) {
	t.Parallel()
	owed := func(v int64) *int64 { return &v }
	full := commercepolicy.Payment{DispatchGate: commercepolicy.DispatchGateFullPay}
	fullWithCheques := commercepolicy.Payment{DispatchGate: commercepolicy.DispatchGateFullPay, ChequeInHandMeetsGate: true}
	advance := commercepolicy.Payment{DispatchGate: commercepolicy.DispatchGateAdvanceMet}
	for _, c := range []struct {
		name  string
		facts query.GateFacts
		met   bool
	}{
		{"full payment refuses one paisa owing", query.GateFacts{Payment: full, OutstandingPaise: owed(1)}, false},
		{"a cheque in hand meets the gate when allowed", query.GateFacts{Payment: fullWithCheques, OutstandingPaise: owed(1), ChequesInHandPaise: 1}, true},
		{"advance met passes a waived order", query.GateFacts{Payment: advance, AdvanceRequiredPaise: 500, Waived: true}, true},
		{"advance short", query.GateFacts{Payment: advance, AdvanceRequiredPaise: 500, AdvancePaidPaise: 499}, false},
		{"rule none never refuses", query.GateFacts{Payment: commercepolicy.Payment{DispatchGate: commercepolicy.DispatchGateNone}, OutstandingPaise: owed(900)}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newSagaWorld(t)
			w.gate.facts = c.facts
			o := w.order(order.StateInvoiced)
			cmd := w.cmd(o.ID())

			require.NoError(t, w.start().Handle(t.Context(), cmd))

			require.Len(t, w.enq.events, 1)
			if c.met {
				require.Equal(t, order.StateDispatching, w.state(o.ID()))
				require.IsType(t, integrationevents.OrderDispatchStartedV1{}, w.enq.events[0])
				return
			}
			require.Equal(t, order.StateInvoiced, w.state(o.ID()), "the order stays invoiced")
			require.Equal(t, dispatchrequest.ReasonPaymentGateNotMet, w.ledger(cmd.AttemptID).Reason())
			got, ok := w.enq.events[0].(integrationevents.OrderDispatchRefusedV1)
			require.True(t, ok, "got %T", w.enq.events[0])
			require.Equal(t, "payment_gate_not_met", got.Reason)
		})
	}
}
