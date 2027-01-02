package query

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// StallCause is why a step of the order sagas reads stalled: one per place a wait has its own way out (AC3b fix wave 3, N6). Every read
// of "stalled" in the orders module goes through [stalled] with its cause, so the registry of ports.StalledStates, keyed by cause, holds
// each one to a Try again route and an end-to-end scenario: a new cause is a new constant here, and stalled_registry_test.go fails until
// it has both, even when it lands under a DTO field that already reads stalled.
type StallCause string

// The causes. A constant added here with no state in ports.StalledStates fails that package's tests.
const (
	// StallTokenPending: the receipt named as an order's token (or earmarked to it) is pending: the order has not answered.
	StallTokenPending StallCause = "token_pending"
	// StallTokenHeld: a receipt held for its order's invoice, whose application has not run.
	StallTokenHeld StallCause = "token_held"
	// StallReceiptCancel: a cancelled receipt whose order step has not been answered.
	StallReceiptCancel StallCause = "receipt_cancel"
	// StallCancelSettlement: an order's cancellation whose settlement has not run.
	StallCancelSettlement StallCause = "cancel_settlement"
	// StallStockRelease: an order's stock release Inventory has not answered.
	StallStockRelease StallCause = "stock_release"
	// StallStockReservation: a confirmed order whose reservation Inventory has not answered.
	StallStockReservation StallCause = "stock_reservation"
	// StallRestock: goods a credit note takes back that Inventory has not said it received.
	StallRestock StallCause = "restock"
	// StallReversal: a reversed credit note's goods that Inventory has not said it took out again.
	StallReversal StallCause = "reversal"
)

// stalled is [messaging.SagaStalled] for one cause: the only place the orders module asks it.
func stalled(_ StallCause, pending bool, since, now time.Time) bool {
	return messaging.SagaStalled(pending, since, now)
}
