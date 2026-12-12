package bridges

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

type supplierFactsReader struct{}

func (supplierFactsReader) SupplierFactsByIDs(context.Context, tenant.ID, []string) ([]purchasequery.SupplierFact, error) {
	return []purchasequery.SupplierFact{{ID: "s1", Name: "Medisun Labs", MfgLicence: "ML-1"}}, nil
}

func (supplierFactsReader) SupplierFactsByNames(context.Context, tenant.ID, []string) (map[string][]purchasequery.SupplierFact, error) {
	return map[string][]purchasequery.SupplierFact{
		"aster pharma": {{ID: "s2", Name: "Aster Pharma"}},
		"Twin":         {{ID: "s3", Name: "Twin"}, {ID: "s4", Name: "twin"}},
	}, nil
}

// landedSuppliers is the interim key source: SUP-1 landed as supplier s1.
type landedSuppliers struct{}

func (landedSuppliers) Known(_ context.Context, _ tenancy.ID, _ bulkimport.Kind, keys []string) (map[string]bulkimport.Known, error) {
	out := map[string]bulkimport.Known{}
	for _, k := range keys {
		if k == "SUP-1" {
			out[k] = bulkimport.Known{RecordID: "s1"}
		}
	}
	return out, nil
}

// The catalogue import sees Purchase's supplier facts as its own: by the key it landed under, and by a name only one
// supplier carries.
func TestSupplierFacts_AnswersPurchaseFacts(t *testing.T) {
	t.Parallel()
	b := SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(supplierFactsReader{}), Keys: landedSuppliers{}}
	got, err := b.Facts(t.Context(), tenant.ID("t"), inventorycommand.SupplierFactsAsk{Keys: []string{"SUP-1", "SUP-9"}, Names: []string{"aster pharma", "Twin"}})
	require.NoError(t, err)
	require.Equal(t, inventorycommand.SupplierFactSet{
		ByKey:  map[string]inventorycommand.SupplierFact{"SUP-1": {ID: "s1", Name: "Medisun Labs", MfgLicence: "ML-1"}},
		ByName: map[string]inventorycommand.SupplierFact{"aster pharma": {ID: "s2", Name: "Aster Pharma"}},
	}, got)
}
