package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// SupplierFacts binds the catalogue import's question (who is this maker: a landed manufacturer key
// or an exact name) to Purchase, which owns the suppliers. It reads through the chunk's transaction
// (the Purchase reader joins the one on ctx, ADR 0072), so a chunk sees the company as it commits.
type SupplierFacts struct {
	Suppliers purchasequery.SupplierFactsHandler
}

var _ inventorycommand.SupplierFactsReader = SupplierFacts{}

// Facts answers the suppliers among ids and the ones exactly one supplier's name matches among names.
func (b SupplierFacts) Facts(ctx context.Context, tenantID tenant.ID, ids, names []string) (inventorycommand.SupplierFactSet, error) {
	got, err := b.Suppliers.Handle(ctx, purchasequery.SupplierFactsQuery{TenantID: tenantID, IDs: ids, Names: names})
	if err != nil {
		return inventorycommand.SupplierFactSet{}, err
	}
	out := inventorycommand.SupplierFactSet{
		ByID:   make(map[string]inventorycommand.SupplierFact, len(got.ByID)),
		ByName: make(map[string]inventorycommand.SupplierFact, len(got.ByName)),
	}
	for id, f := range got.ByID {
		out.ByID[id] = inventorycommand.SupplierFact(f)
	}
	for name, f := range got.ByName {
		out.ByName[name] = inventorycommand.SupplierFact(f)
	}
	return out, nil
}
