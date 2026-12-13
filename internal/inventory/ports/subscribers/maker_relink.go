package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// HandlerMakerRelink is the CI-stable handler name. DO NOT rename.
const HandlerMakerRelink = "inventory.subscribers.MakerRelink"

// makerLinker is the handler that links the products waiting on landed suppliers.
type makerLinker interface {
	Handle(ctx context.Context, cmd command.LinkMakersCommand) (command.LinkMakersResult, error)
}

// MakerRelinkSubscriber links a product to its maker when the supplier that maker names lands
// (purchase.suppliers_imported.v1; owner decision 2026-12-13, ADR 0081/0084 addendum). A product row
// that names its maker by a supplier source key lands at once, with the key kept as the wait
// ([product.Product.PendingMakerKey]), whether the supplier row is held, later, or fixed and retried; the
// chunk event of the supplier landing (its first import or a retry) names every landed key in its
// claims. Purchase never calls Inventory: this is Inventory reading the fact and changing its own
// products. The key is the company's own (a key is unique per company), not the import's: the importer
// resolves a manufacturer_key company-wide, so a product of an earlier import waits on the same key.
//
// Audit: the router's audit middleware records one row per consumed message (the event type and the
// company); the products the link changed are named by the inventory.product_updated.v1 (changed_fields
// manufacturer) each link writes to the outbox in its own transaction (ADR 0027: the outbox is the audit log).
//
// arch-test:idempotency-via-aggregate-state — a link clears the product's pending maker key in the same
// transaction as the maker, so a redelivery finds nothing waiting and changes nothing.
type MakerRelinkSubscriber struct {
	link makerLinker
	log  *slog.Logger
}

// NewMakerRelinkSubscriber wires the subscriber.
func NewMakerRelinkSubscriber(link makerLinker, log *slog.Logger) *MakerRelinkSubscriber {
	if link == nil || log == nil {
		panic("subscribers: NewMakerRelinkSubscriber handler and log required")
	}
	return &MakerRelinkSubscriber{link: link, log: log}
}

// Handle is the typed cqrs handler for purchase.suppliers_imported.v1.
func (s *MakerRelinkSubscriber) Handle(ctx context.Context, evt *purchaseevents.SuppliersImportedV1) error {
	if len(evt.Claims) == 0 {
		return nil
	}
	if envelope, ok := tenancy.FromContext(ctx); !ok || envelope.String() != evt.TenantIDClaim.String() {
		return messaging.NonRetryable(fmt.Errorf("inventory maker relink: envelope tenant %q does not match payload tenant %s", envelope, evt.TenantIDClaim))
	}
	keys := make([]string, len(evt.Claims))
	for i, c := range evt.Claims {
		keys[i] = c.SourceKey
	}
	out, err := s.link.Handle(ctx, command.LinkMakersCommand{
		TenantID:     tenant.ID(evt.TenantIDClaim.String()),
		Actor:        bulkimport.Actor{MembershipID: evt.ActorMembershipID, OperatorPersonID: evt.OperatorPersonID},
		SupplierKeys: keys,
	})
	if len(out.Refused) > 0 {
		s.log.WarnContext(ctx, "inventory: rejected a supplier name as a product maker",
			"tenant_id", evt.TenantIDClaim, "import_id", evt.ImportID, "refused_product_ids", out.Refused)
	}
	if err != nil {
		return fmt.Errorf("inventory maker relink: %w", err)
	}
	return nil
}
