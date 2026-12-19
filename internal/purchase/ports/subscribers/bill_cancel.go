package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// HandlerBillCancelledReleaseReceipts is the CI-stable name of the receipts' side of a cancelled bill. DO NOT rename.
const HandlerBillCancelledReleaseReceipts = "purchase.subscribers.BillCancelledReleaseReceipts"

// arch-test:idempotency-via-state-machine — a receipt remembers the cancelled bills it has released
// (goods_receipts.released_bill_ids), so a redelivery changes nothing and a half-applied event finishes.

// BillCancelledSubscriber gives a cancelled bill's quantities back to the receipts it billed.
type BillCancelledSubscriber struct {
	release command.ReleaseReceiptBillingHandler
}

// NewBillCancelledSubscriber wires the subscriber.
func NewBillCancelledSubscriber(release command.ReleaseReceiptBillingHandler) *BillCancelledSubscriber {
	return &BillCancelledSubscriber{release: release}
}

// Handle is the typed cqrs handler for `purchase.bill_cancelled.v1`: one receipt, one transaction.
func (s *BillCancelledSubscriber) Handle(ctx context.Context, evt *integrationevents.BillCancelledV1) error {
	for _, r := range evt.Receipts {
		lines := make([]goodsreceipt.BillQty, 0, len(r.Lines))
		for _, l := range r.Lines {
			lines = append(lines, goodsreceipt.BillQty{LineNo: l.LineNo, Qty: l.Qty})
		}
		if err := s.release.Handle(ctx, command.ReleaseReceiptBillingCommand{
			TenantID: tenant.ID(evt.TenantIDClaim.String()), Receipt: r.ReceiptID.String(),
			BillID: evt.BillID.String(), Lines: lines,
		}); err != nil {
			return fmt.Errorf("purchase bill-cancelled: receipt %s: %w", r.ReceiptID, err)
		}
	}
	return nil
}

// BillCancelledHandlers returns the handler; a nil subscriber yields none.
func BillCancelledHandlers(s *BillCancelledSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerBillCancelledReleaseReceipts, s.Handle))}
}
