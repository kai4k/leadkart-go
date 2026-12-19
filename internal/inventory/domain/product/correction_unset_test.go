package product_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// A blank field is filled (Fill), never corrected: a correction naming one is refused whole.
func TestProduct_Correct_RefusesUnsetFields(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil,
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "k1"}, product.ImportSpec{SKU: "IMP-1", Name: "Imported"}, fixedNow)
	require.NoError(t, err)
	p.PullEvents()
	text, hsn := "10x10", "3004"

	err = p.Correct(actor, product.Correction{HSNCode: &hsn, PackSize: &text, DosageForm: &text}, "typed wrong", fixedNow)

	require.ErrorIs(t, err, completeness.ErrNotSet)
	var unset *completeness.NotSetError
	require.ErrorAs(t, err, &unset)
	require.Equal(t, completeness.KindProduct, unset.Kind)
	require.ElementsMatch(t, []string{product.FieldDosageForm, product.FieldPackSize, product.FieldHSNCode}, unset.Fields)
	require.Empty(t, p.HSNCode())
	require.Empty(t, p.PullEvents())
}
