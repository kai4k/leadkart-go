//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; every statement runs on the test's context.

package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

var errOutboxDown = errors.New("outbox down")

type failingOutbox struct{}

func (failingOutbox) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errOutboxDown
}

// The decision, the hold and the answer commit together: an answer that cannot be enqueued leaves no
// decision and no hold, held or short, so the redelivery decides the request afresh.
func TestReserveOrderStock_DecisionAndAnswerCommitTogether(t *testing.T) {
	// arch-test:serial — an integration test on the shared container (serial by default)
	for name, qty := range map[string]int64{"held": 10, "short": 500} {
		t.Run(name, func(t *testing.T) {
			rig := newReservationRig(t)
			p, b := rig.seedStockedBatch(t, 100)
			requestID := uuid.New()
			h := command.NewReserveOrderStockHandler(rig.tx, rig.batches, rig.movements, rig.movements, rig.requests,
				failingOutbox{}, rig.policy, rig.clk, rig.newMID)

			_, err := h.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: requestID, TenantID: rig.tid,
				OrderID: uuid.NewString(), ActorMembershipID: rig.actor,
				Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: qty}}})

			require.ErrorIs(t, err, errOutboxDown)
			require.Zero(t, rig.reserved(t, b))
			_, err = rig.requests.GetByID(rig.ctx, rig.tid, stockrequest.ID(requestID.String()))
			require.ErrorIs(t, err, stockrequest.ErrNotFound)
		})
	}
}
