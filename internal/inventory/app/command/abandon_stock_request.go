package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// AbandonStockRequestCommand is Purchase or Orders giving up on a request Inventory has not answered. RequestID and
// SourceID are those of the request given up on.
type AbandonStockRequestCommand struct {
	TenantID  tenancy.ID
	RequestID uuid.UUID
	Kind      stockrequest.Kind
	SourceID  string
	Actor     memberid.ID
}

// AbandonStockRequestHandler settles a request through the ledger: an undecided one is refused as abandoned,
// so a late delivery of it moves nothing; a decided one is answered again as it was decided.
type AbandonStockRequestHandler struct{ host requestHost }

// NewAbandonStockRequestHandler wires the handler. Every argument is required.
func NewAbandonStockRequestHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, outbox OutboxEnqueuer, now func() time.Time) AbandonStockRequestHandler {
	if uow == nil || requests == nil || outbox == nil || now == nil {
		panic("command: NewAbandonStockRequestHandler requires every dependency")
	}
	return AbandonStockRequestHandler{host: newRequestHost(uow, requests, outbox, now)}
}

// Handle refuses the request, or repeats its answer.
func (h AbandonStockRequestHandler) Handle(ctx context.Context, cmd AbandonStockRequestCommand) error {
	req := requestOf{tenantID: cmd.TenantID, id: cmd.RequestID, kind: cmd.Kind, sourceID: cmd.SourceID, actor: cmd.Actor}
	return h.host.run(ctx, req, func(context.Context) (decision, error) {
		tid, at := h.host.stamp(cmd.TenantID)
		reason := stockrequest.ReasonAbandoned
		switch cmd.Kind {
		case stockrequest.KindPurchaseReceipt:
			return decision{reason: reason, answer: integrationevents.PurchasedStockRefusedV1{ReceiptID: cmd.RequestID,
				Reason: string(reason), TenantIDClaim: tid, OccurredAtUTC: at}}, nil
		case stockrequest.KindMakerReturn:
			return decision{reason: reason, answer: integrationevents.StockReturnRefusedV1{NoteID: cmd.RequestID,
				Reason: string(reason), TenantIDClaim: tid, OccurredAtUTC: at}}, nil
		case stockrequest.KindPurchaseReversal:
			return decision{reason: reason, answer: integrationevents.PurchaseReversalRefusedV1{RequestID: cmd.RequestID,
				ReceiptID: uuidOf(cmd.SourceID), Reason: string(reason), TenantIDClaim: tid, OccurredAtUTC: at}}, nil
		case stockrequest.KindCustomerReturnReversal:
			return decision{reason: reason, answer: integrationevents.CustomerReturnReversalRefusedV1{RequestID: cmd.RequestID,
				CreditNoteID: uuidOf(cmd.SourceID), Reason: string(reason), TenantIDClaim: tid, OccurredAtUTC: at}}, nil
		}
		return decision{}, fmt.Errorf("%w: a %q request cannot be abandoned", batch.ErrInvalid, cmd.Kind)
	})
}
