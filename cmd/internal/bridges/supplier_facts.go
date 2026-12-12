package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// SupplierKeys answers the suppliers an import landed under source keys, key to supplier id.
//
// Interim: Purchase will carry its suppliers' keys itself and answer them in SupplierFactsQuery.Keys
// (design 2026-12-12 §4.2.2); until it does, the imports ledger (bulkimport.Ledger) is the source.
type SupplierKeys interface {
	Known(ctx context.Context, tenantID tenancy.ID, kind bulkimport.Kind, keys []string) (map[string]bulkimport.Known, error)
}

// SupplierFacts binds the catalogue import's question (who is this maker: a landed manufacturer key
// or an exact name) to Purchase, which owns the suppliers. It is a read only, on its own connection
// (a parent committed before the chunk began is visible; one that commits meanwhile makes the row
// wait, design 2026-12-12 §4.2.2).
type SupplierFacts struct {
	Suppliers purchasequery.SupplierFactsHandler
	Keys      SupplierKeys
}

var _ inventorycommand.SupplierFactsReader = SupplierFacts{}

// Facts answers the suppliers landed under ask.Keys and the ones exactly one supplier's name matches
// among ask.Names.
func (b SupplierFacts) Facts(ctx context.Context, tenantID tenant.ID, ask inventorycommand.SupplierFactsAsk) (inventorycommand.SupplierFactSet, error) {
	var (
		known map[string]bulkimport.Known
		ids   []string
	)
	if len(ask.Keys) > 0 {
		var err error
		if known, err = b.Keys.Known(ctx, tenancy.ID(tenantID.String()), bulkimport.KindSuppliers, ask.Keys); err != nil {
			return inventorycommand.SupplierFactSet{}, err
		}
		for _, k := range known {
			ids = append(ids, k.RecordID)
		}
	}
	got, err := b.Suppliers.Handle(ctx, purchasequery.SupplierFactsQuery{TenantID: tenantID, IDs: ids, Names: ask.Names})
	if err != nil {
		return inventorycommand.SupplierFactSet{}, err
	}
	out := inventorycommand.SupplierFactSet{
		ByKey:  make(map[string]inventorycommand.SupplierFact, len(known)),
		ByName: make(map[string]inventorycommand.SupplierFact, len(got.ByName)),
	}
	for key, k := range known {
		if f, ok := got.ByID[k.RecordID]; ok {
			out.ByKey[key] = inventorycommand.SupplierFact(f)
		}
	}
	for name, f := range got.ByName {
		out.ByName[name] = inventorycommand.SupplierFact(f)
	}
	return out, nil
}
