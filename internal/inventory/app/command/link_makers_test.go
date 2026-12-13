package command_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func linkWorld(t *testing.T, suppliers ...command.SupplierFact) (productWorld, command.LinkMakersHandler) {
	t.Helper()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional, suppliers...)
	return w, command.NewLinkMakersHandler(w.products, newFakeBatchRepo(), w.suppliers, func() time.Time { return fixedNow })
}

func TestLinkMakers_LinksTheProductsWaitingOnALandedSupplier(t *testing.T) {
	t.Parallel()
	acme := command.SupplierFact{ID: uuid.NewString(), Name: "Acme Labs"}
	w, h := linkWorld(t, acme)
	res := w.commit(t,
		productRow("1001", "WAITS", gst("5"), maker("", "S1")),
		productRow("1002", "WAITS TOO", gst("5"), maker("printed", "S1")),
		productRow("1003", "OTHER", gst("5"), maker("", "S2")))
	w.suppliers.keys["S1"] = acme.ID

	out, err := h.Handle(t.Context(), command.LinkMakersCommand{TenantID: w.tid, Actor: w.actor, SupplierKeys: []string{"S1"}})
	require.NoError(t, err)
	require.Len(t, out.Linked, 1)
	require.Len(t, out.Linked[0].ProductIDs, 2)
	for _, i := range []int{0, 1} {
		p := w.stored(t, res.Rows[i].ID)
		require.Equal(t, "Acme Labs", p.Manufacturer())
		require.Empty(t, p.PendingMakerKey())
	}
	require.Equal(t, "S2", w.stored(t, res.Rows[2].ID).PendingMakerKey(), "a supplier that did not land links nothing")
}

func TestLinkMakers_AMakerSetByHandIsKept(t *testing.T) {
	t.Parallel()
	acme := command.SupplierFact{ID: uuid.NewString(), Name: "Acme Labs"}
	w, h := linkWorld(t, acme)
	res := w.commit(t, productRow("1001", "WAITS", gst("5"), maker("", "S1")))
	hand := "By Hand"
	require.NoError(t, w.products.UpdateByID(t.Context(), w.tid, w.stored(t, res.Rows[0].ID).ID(), func(p *product.Product) (bool, error) {
		return true, p.Update(membership.ID(w.actor.MembershipID.String()), product.UpdateSpec{Manufacturer: &hand}, fixedNow)
	}))
	w.suppliers.keys["S1"] = acme.ID

	out, err := h.Handle(t.Context(), command.LinkMakersCommand{TenantID: w.tid, Actor: w.actor, SupplierKeys: []string{"S1"}})
	require.NoError(t, err)
	require.Empty(t, out.Linked)
	require.Equal(t, "By Hand", w.stored(t, res.Rows[0].ID).Manufacturer())
}

func TestLinkMakers_ARedeliveryChangesNothing(t *testing.T) {
	t.Parallel()
	acme := command.SupplierFact{ID: uuid.NewString(), Name: "Acme Labs"}
	w, h := linkWorld(t, acme)
	w.commit(t, productRow("1001", "WAITS", gst("5"), maker("", "S1")))
	w.suppliers.keys["S1"] = acme.ID
	cmd := command.LinkMakersCommand{TenantID: w.tid, Actor: w.actor, SupplierKeys: []string{"S1"}}
	first, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Len(t, first.Linked, 1)
	again, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Empty(t, again.Linked)
}

func TestLinkMakers_NoKeysIsNothing(t *testing.T) {
	t.Parallel()
	w, h := linkWorld(t)
	out, err := h.Handle(t.Context(), command.LinkMakersCommand{TenantID: w.tid, Actor: w.actor})
	require.NoError(t, err)
	require.Empty(t, out.Linked)
}

func linkBatchWorld(t *testing.T, suppliers ...command.SupplierFact) (batchWorld, command.LinkMakersHandler) {
	t.Helper()
	w := newBatchWorld(t, suppliers...)
	return w, command.NewLinkMakersHandler(w.products, w.batches, w.suppliers, func() time.Time { return fixedNow })
}

func TestLinkMakers_BatchesGetWhatTheImportWouldHaveSet(t *testing.T) {
	t.Parallel()
	acme := command.SupplierFact{ID: uuid.NewString(), Name: "Acme Labs", MfgLicence: "ML-77"}
	w, h := linkBatchWorld(t, acme)
	res := w.commit(t,
		batchRow("B1", "1001", "NB1", batchMaker("", "S1", "")),
		batchRow("B2", "1001", "NB2", batchMaker("", "S2", "")))
	require.Equal(t, []string{"expiry_date", "mrp", "purchase_price", "manufacturer_name", "manufacturing_licence_number"}, fieldsOf(res.Rows[0]))
	w.suppliers.keys["S1"] = acme.ID

	out, err := h.Handle(t.Context(), command.LinkMakersCommand{TenantID: w.tid, Actor: w.actor, SupplierKeys: []string{"S1"}})
	require.NoError(t, err)
	require.Len(t, out.Linked, 1)
	require.Len(t, out.Linked[0].BatchIDs, 1)
	b := w.stored(t, res.Rows[0].ID)
	require.Equal(t, acme.ID, b.SupplierID())
	require.Equal(t, "Acme Labs", b.ManufacturerName())
	require.Equal(t, "ML-77", b.ManufacturingLicenceNumber())
	require.NotContains(t, fieldsOfBatch(b), "manufacturer_name", "the gaps clear")
	require.Equal(t, "S2", w.stored(t, res.Rows[1].ID).PendingMakerKey())
}

func TestLinkMakers_ABatchMakerNamedByHandIsKept(t *testing.T) {
	t.Parallel()
	acme := command.SupplierFact{ID: uuid.NewString(), Name: "Acme Labs"}
	w, h := linkBatchWorld(t, acme)
	res := w.commit(t, batchRow("B1", "1001", "NB1", batchMaker("", "S1", "")))
	hand := "By Hand Pharma"
	require.NoError(t, w.batches.UpdateByID(t.Context(), w.tid, w.stored(t, res.Rows[0].ID).ID(), func(b *batch.Batch) (bool, error) {
		return true, b.Fill(membership.ID(w.actor.MembershipID.String()), batch.Fill{ManufacturerName: &hand}, fixedNow)
	}))
	w.suppliers.keys["S1"] = acme.ID
	out, err := h.Handle(t.Context(), command.LinkMakersCommand{TenantID: w.tid, Actor: w.actor, SupplierKeys: []string{"S1"}})
	require.NoError(t, err)
	require.Empty(t, out.Linked)
	require.Equal(t, "By Hand Pharma", w.stored(t, res.Rows[0].ID).ManufacturerName())
	require.Empty(t, w.stored(t, res.Rows[0].ID).SupplierID())
}

// The records a committed chunk named: the keys they wait on are linked when the supplier has landed
// meanwhile (the chunk's facts were read before it committed), which closes the race with the supplier's
// own landing event.
func TestLinkMakers_TheRecordsOfACommittedChunkLinkToASupplierThatLandedMeanwhile(t *testing.T) {
	t.Parallel()
	acme := command.SupplierFact{ID: uuid.NewString(), Name: "Acme Labs"}
	w, h := linkWorld(t, acme)
	res := w.commit(t,
		productRow("1001", "WAITS", gst("5"), maker("", "S1")),
		productRow("1002", "OTHER", gst("5"), maker("", "S2")))
	w.suppliers.keys["S1"] = acme.ID // landed after the chunk read its facts

	out, err := h.LinkWaiting(t.Context(), command.LinkWaitingCommand{TenantID: w.tid, Actor: w.actor,
		ProductIDs: []product.ID{product.ID(res.Rows[0].ID), product.ID(res.Rows[1].ID)}})
	require.NoError(t, err)
	require.Len(t, out.Linked, 1)
	require.Equal(t, "Acme Labs", w.stored(t, res.Rows[0].ID).Manufacturer())
	require.Equal(t, "S2", w.stored(t, res.Rows[1].ID).PendingMakerKey(), "a supplier that has not landed links nothing")
}

func TestLinkMakers_ProductsAreLinkedInChunksNotOneTransactionEach(t *testing.T) {
	t.Parallel()
	acme := command.SupplierFact{ID: uuid.NewString(), Name: "Acme Labs"}
	w, h := linkWorld(t, acme)
	rows := make([]command.ImportProductRow, 0, 1200)
	for i := range 1200 {
		rows = append(rows, productRow(fmt.Sprintf("P%d", i), fmt.Sprintf("N%d", i), gst("5"), maker("", "S1")))
	}
	w.commit(t, rows...)
	w.suppliers.keys["S1"] = acme.ID
	before := w.products.UpdateCalls
	out, err := h.Handle(t.Context(), command.LinkMakersCommand{TenantID: w.tid, Actor: w.actor, SupplierKeys: []string{"S1"}})
	require.NoError(t, err)
	require.Len(t, out.Linked[0].ProductIDs, 1200)
	require.Equal(t, before+3, w.products.UpdateCalls, "1200 products are three transactions of at most 500")
}
