package product_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func importedNaming(t *testing.T, key, printed string) *product.Product {
	t.Helper()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(),
		product.ImportSpec{SKU: "1001", Name: "X", Manufacturer: printed, PendingMakerKey: key}, fixedNow)
	require.NoError(t, err)
	_ = p.PullEvents()
	return p
}

func TestLinkMaker_LinksWhenTheKeyIsPending(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	require.Equal(t, "SUP-1", p.PendingMakerKey())
	_, _, by := freshIDs(t)
	changed, err := p.LinkMaker("SUP-1", "  Acme Labs ", by, fixedNow)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "Acme Labs", p.Manufacturer())
	require.Empty(t, p.PendingMakerKey())
	evs := p.PullEvents()
	require.Len(t, evs, 1)
	ev := evs[0].(product.UpdatedEvent)
	require.Equal(t, []string{"manufacturer"}, ev.ChangedFields)
	require.Equal(t, by, ev.ActorID)
}

func TestLinkMaker_TakesTheSupplierNameOverThePrintedText(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "acme")
	changed, err := p.LinkMaker("SUP-1", "Acme Labs", "", fixedNow)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "Acme Labs", p.Manufacturer())
}

func TestLinkMaker_IsIdempotent(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	_, err := p.LinkMaker("SUP-1", "Acme Labs", "", fixedNow)
	require.NoError(t, err)
	_ = p.PullEvents()
	changed, err := p.LinkMaker("SUP-1", "Acme Labs", "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Empty(t, p.PullEvents(), "a redelivery changes and records nothing")
}

func TestLinkMaker_AWrongKeyIsANoOp(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "printed")
	changed, err := p.LinkMaker("SUP-2", "Other", "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, "printed", p.Manufacturer())
	require.Equal(t, "SUP-1", p.PendingMakerKey())
	require.Empty(t, p.PullEvents())
}

func TestLinkMaker_NeverOverwritesAMakerSetByHand(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	_, _, editor := freshIDs(t)
	require.NoError(t, p.Update(editor, product.UpdateSpec{Manufacturer: ptr("Hand Made Pharma")}, fixedNow))
	require.Empty(t, p.PendingMakerKey(), "a hand edit settles the maker for good")
	_ = p.PullEvents()
	changed, err := p.LinkMaker("SUP-1", "Acme Labs", "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, "Hand Made Pharma", p.Manufacturer())
}

func TestLinkMaker_AProductMadeByHandHasNoPendingKey(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "", "")
	changed, err := p.LinkMaker("SUP-1", "Acme", "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
}

func TestLinkMaker_RefusesANameTooLong(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	_, err := p.LinkMaker("SUP-1", repeat("a", product.ManufacturerMaxLen+1), "", fixedNow)
	require.ErrorIs(t, err, product.ErrInvalid)
	require.Equal(t, "SUP-1", p.PendingMakerKey())
}

func TestImport_PendingMakerKeyIsBounded(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	_, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(),
		product.ImportSpec{SKU: "1001", Name: "X", PendingMakerKey: repeat("k", 201)}, fixedNow)
	require.ErrorIs(t, err, product.ErrInvalid)
}

func repeat(s string, n int) string { return strings.Repeat(s, n) }

func TestUpdate_AnEditThatLeavesTheMakerAloneKeepsTheWait(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	_, _, editor := freshIDs(t)
	require.NoError(t, p.Update(editor, product.UpdateSpec{Name: ptr("Renamed"), Manufacturer: ptr("")}, fixedNow))
	require.Equal(t, "SUP-1", p.PendingMakerKey(), "a form that sends the maker unchanged is no hand edit of it")
}

func TestNormaliseImport_AMakerKeyThatNamesNoSupplierIsDroppedSilently(t *testing.T) {
	t.Parallel()
	spec, notes := product.NormaliseImport(product.ImportSpec{SKU: "1", Name: "X", PendingMakerKey: repeat("k", 201)})
	require.Empty(t, spec.PendingMakerKey)
	require.Empty(t, notes)
	spec, _ = product.NormaliseImport(product.ImportSpec{SKU: "1", Name: "X", PendingMakerKey: " S1 "})
	require.Equal(t, "S1", spec.PendingMakerKey)
}
