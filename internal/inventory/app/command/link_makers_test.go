package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func linkWorld(t *testing.T, suppliers ...command.SupplierFact) (productWorld, command.LinkMakersHandler) {
	t.Helper()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional, suppliers...)
	return w, command.NewLinkMakersHandler(w.products, w.suppliers, func() time.Time { return fixedNow })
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
