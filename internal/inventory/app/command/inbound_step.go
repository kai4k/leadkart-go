package command

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// inboundStep gives the ids a new batch and its inbound row need and calls the ONE domain rule of
// "a batch with its inbound stock", [receiving.Receive] strict: adding a batch by hand (AddBatch, with
// opening stock) and receiving purchased stock (ReceivePurchasedStock) both build through it, as does
// the import (lenient), so every rule of a new batch holds on every path. It writes nothing: the
// caller persists the batch and the movement in its own transaction, so a refusal leaves the database
// untouched.
type inboundStep struct {
	newBatchID    func() batch.ID
	newMovementID func() stockmovement.ID
}

// inboundLine is what one inbound movement records on the ledger.
type inboundLine struct {
	Actor           membership.ID
	Quantity        int64
	Reason          string
	SourceReference *string
}

// newBatch builds a batch of p from spec and, when in.Quantity > 0, applies the inbound and returns its
// ledger row (nil otherwise). Refusals: batch.ErrManufactureDateInFuture, batch.ErrInvalid,
// batch.ErrExpired.
func (s inboundStep) newBatch(p *product.Product, spec batch.Spec, in inboundLine, now time.Time, w batch.SaleWindow) (*batch.Batch, *stockmovement.Movement, error) {
	b, m, _, err := receiving.Receive(batch.ReceiptSpec{
		BatchID: s.newBatchID(), MovementID: s.newMovementID().String(), ProductID: p.ID(), TenantID: p.TenantID(),
		Actor: in.Actor, Printed: batch.PrintedOf(spec), Reason: in.Reason, SourceReference: in.SourceReference, At: now,
	}, in.Quantity, w, product.Strict)
	return b, m, err
}

// movement is the inbound ledger row of in on b, after the movement was applied to b.
func (s inboundStep) movement(b *batch.Batch, in inboundLine, now time.Time) (*stockmovement.Movement, error) {
	return receiving.NewInboundMovement(b, batch.ReceiptSpec{
		MovementID: s.newMovementID().String(), Actor: in.Actor, Reason: in.Reason, SourceReference: in.SourceReference, At: now,
	}, in.Quantity, product.Strict)
}
