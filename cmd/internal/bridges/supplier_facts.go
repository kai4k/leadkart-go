package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// SupplierFacts binds the catalogue import's question (who is this maker: a landed manufacturer key
// or an exact name) to Purchase, which owns the suppliers and the source keys they landed under
// (design 2026-12-12 §4.2.2). It is a read only, on its own connection (a parent committed before the
// chunk began is visible; one that commits meanwhile makes the row wait).
type SupplierFacts struct {
	Suppliers purchasequery.SupplierFactsHandler
}

var _ inventorycommand.SupplierFactsReader = SupplierFacts{}

// Facts answers the suppliers landed under ask.Keys and the ones exactly one supplier's name matches
// among ask.Names.
func (b SupplierFacts) Facts(ctx context.Context, tenantID tenant.ID, ask inventorycommand.SupplierFactsAsk) (inventorycommand.SupplierFactSet, error) {
	got, err := b.Suppliers.Handle(ctx, purchasequery.SupplierFactsQuery{TenantID: tenantID, Keys: ask.Keys, Names: ask.Names})
	if err != nil {
		return inventorycommand.SupplierFactSet{}, err
	}
	out := inventorycommand.SupplierFactSet{
		ByKey:  make(map[string]inventorycommand.SupplierFact, len(got.ByKey)),
		ByName: make(map[string]inventorycommand.SupplierFact, len(got.ByName)),
	}
	for key, f := range got.ByKey {
		out.ByKey[key] = inventorycommand.SupplierFact(f)
	}
	for name, f := range got.ByName {
		out.ByName[name] = inventorycommand.SupplierFact(f)
	}
	return out, nil
}
