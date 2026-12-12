package bridges

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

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

// The catalogue import sees Purchase's supplier facts as its own: by id, and by a name only one
// supplier carries.
func TestSupplierFacts_AnswersPurchaseFacts(t *testing.T) {
	t.Parallel()
	b := SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(supplierFactsReader{})}
	got, err := b.Facts(t.Context(), tenant.ID("t"), []string{"s1"}, []string{"aster pharma", "Twin"})
	require.NoError(t, err)
	require.Equal(t, inventorycommand.SupplierFactSet{
		ByID:   map[string]inventorycommand.SupplierFact{"s1": {ID: "s1", Name: "Medisun Labs", MfgLicence: "ML-1"}},
		ByName: map[string]inventorycommand.SupplierFact{"aster pharma": {ID: "s2", Name: "Aster Pharma"}},
	}, got)
}

func (supplierFactsReader) SupplierFactsByKeys(context.Context, tenant.ID, []string) (map[string]purchasequery.SupplierFact, error) {
	return map[string]purchasequery.SupplierFact{}, nil
}
