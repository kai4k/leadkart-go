package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// The handler names are CI-stable. DO NOT rename.
const (
	// HandlerMakerRelink consumes purchase.suppliers_imported.v1.
	HandlerMakerRelink = "inventory.subscribers.MakerRelink"
	// HandlerMakerRelinkProducts consumes inventory.products_registered.v1 (Inventory's own import chunks).
	HandlerMakerRelinkProducts = "inventory.subscribers.MakerRelinkProducts"
	// HandlerMakerRelinkBatches consumes inventory.batches_registered.v1.
	HandlerMakerRelinkBatches = "inventory.subscribers.MakerRelinkBatches"
)

// makerLinker is the handler that links the products and batches waiting on landed suppliers.
type makerLinker interface {
	Handle(ctx context.Context, cmd command.LinkMakersCommand) (command.LinkMakersResult, error)
	LinkWaiting(ctx context.Context, cmd command.LinkWaitingCommand) (command.LinkMakersResult, error)
}

// MakerRelinkSubscriber links a product's or batch's maker when the supplier that maker names lands (owner
// decision 2026-12-13, ADR 0081/0084 addendum). An import row that names its maker by a supplier source key
// lands at once, with the key kept as the wait ([product.Product.PendingMakerKey],
// [batch.Batch.PendingMakerKey]), whether the supplier row is held, later, or fixed and retried. Two events
// close the wait, whichever commits second, so neither order leaves a record waiting for ever:
//   - purchase.suppliers_imported.v1: the chunk event of the supplier landing (its first import, a retry or
//     the cascade) names every landed key in its claims, and the records waiting on them are linked;
//   - inventory.products_registered.v1 and inventory.batches_registered.v1 of an import: the records the
//     chunk landed are linked to any supplier that landed after the chunk read its facts (the supplier's
//     own event may have been handled before the chunk committed).
//
// Purchase never calls Inventory: this is Inventory reading the fact and changing its own records. The key
// is the company's (a key is unique per company), not the import's: the importer resolves
// manufacturer_key company-wide, so a record of an earlier import waits on the same key. A later sheet that
// reuses a key names the same maker, so linking then is correct.
//
// Audit: the router's audit middleware records one row per consumed message; the handler annotates it
// ([messaging.AnnotateAudit]) with its own name and the ids it linked, per supplier key, so the row names
// what changed and is told apart from the imports module's row for the same message. Each link also writes
// the record's own updated or filled event to the outbox (ADR 0027).
//
// arch-test:idempotency-via-aggregate-state — a link clears the record's pending maker key in the same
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

// checkEnvelope refuses a message whose envelope tenant is not its payload's.
func checkEnvelope(ctx context.Context, what string, payloadTenant uuid.UUID) error {
	if envelope, ok := tenancy.FromContext(ctx); !ok || envelope.String() != payloadTenant.String() {
		return messaging.NonRetryable(fmt.Errorf("inventory maker relink %s: envelope tenant %q does not match payload tenant %s", what, envelope, payloadTenant))
	}
	return nil
}

// Handle is the typed cqrs handler for purchase.suppliers_imported.v1.
func (s *MakerRelinkSubscriber) Handle(ctx context.Context, evt *purchaseevents.SuppliersImportedV1) error {
	if len(evt.Claims) == 0 {
		return nil
	}
	if err := checkEnvelope(ctx, "suppliers", evt.TenantIDClaim); err != nil {
		return err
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
	return s.finish(ctx, HandlerMakerRelink, evt.TenantIDClaim, evt.ImportID, out, err)
}

// HandleProductsRegistered is the typed cqrs handler for inventory.products_registered.v1: the products of an
// import chunk are linked to a supplier that landed meanwhile.
func (s *MakerRelinkSubscriber) HandleProductsRegistered(ctx context.Context, evt *inventoryevents.ProductsRegisteredV1) error {
	if evt.Source != "import" || len(evt.Items) == 0 {
		return nil
	}
	if err := checkEnvelope(ctx, "products", evt.TenantIDClaim); err != nil {
		return err
	}
	ids := make([]product.ID, len(evt.Items))
	for i, it := range evt.Items {
		ids[i] = product.ID(it.ProductID.String())
	}
	out, err := s.link.LinkWaiting(ctx, command.LinkWaitingCommand{TenantID: tenant.ID(evt.TenantIDClaim.String()), Actor: bulkimport.Actor{MembershipID: evt.CreatedByMembershipID}, ProductIDs: ids})
	return s.finish(ctx, HandlerMakerRelinkProducts, evt.TenantIDClaim, evt.ImportID, out, err)
}

// HandleBatchesRegistered is the typed cqrs handler for inventory.batches_registered.v1.
func (s *MakerRelinkSubscriber) HandleBatchesRegistered(ctx context.Context, evt *inventoryevents.BatchesRegisteredV1) error {
	if evt.Source != "import" || len(evt.Items) == 0 {
		return nil
	}
	if err := checkEnvelope(ctx, "batches", evt.TenantIDClaim); err != nil {
		return err
	}
	ids := make([]batch.ID, len(evt.Items))
	for i, it := range evt.Items {
		ids[i] = batch.ID(it.BatchID.String())
	}
	out, err := s.link.LinkWaiting(ctx, command.LinkWaitingCommand{TenantID: tenant.ID(evt.TenantIDClaim.String()), Actor: bulkimport.Actor{MembershipID: evt.CreatedByMembershipID}, BatchIDs: ids})
	return s.finish(ctx, HandlerMakerRelinkBatches, evt.TenantIDClaim, evt.ImportID, out, err)
}

// finish annotates the audit row, tells the refused records, and answers the handler's error.
func (s *MakerRelinkSubscriber) finish(ctx context.Context, handler string, tenantID, importID uuid.UUID, out command.LinkMakersResult, err error) error {
	type linked struct {
		SupplierKey string   `json:"supplier_key"`
		ProductIDs  []string `json:"product_ids,omitzero"`
		BatchIDs    []string `json:"batch_ids,omitzero"`
	}
	details := struct {
		Linked  []linked `json:"linked,omitzero"`
		Refused []string `json:"refused,omitzero"`
	}{Refused: out.Refused}
	for _, l := range out.Linked {
		d := linked{SupplierKey: l.SupplierKey}
		for _, id := range l.ProductIDs {
			d.ProductIDs = append(d.ProductIDs, id.String())
		}
		for _, id := range l.BatchIDs {
			d.BatchIDs = append(d.BatchIDs, id.String())
		}
		details.Linked = append(details.Linked, d)
	}
	messaging.AnnotateAudit(ctx, handler, details)
	if len(out.Refused) > 0 {
		s.log.WarnContext(ctx, "inventory: rejected a supplier name as a maker",
			"tenant_id", tenantID, "import_id", importID, "refused_ids", out.Refused)
	}
	if err != nil {
		return fmt.Errorf("inventory maker relink: %w", err)
	}
	return nil
}
