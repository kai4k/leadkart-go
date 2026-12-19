package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func TestCorrectProduct_AppliesAndAnswersNotFoundFirst(t *testing.T) {
	t.Parallel()
	products := newFakeProductRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, products, tid, actor, "CORR-P1")
	h := command.NewCorrectProductHandler(products, func() time.Time { return fixedNow })
	cmd := command.CorrectProductCommand{
		TenantID: tid, ActorMembershipID: actor, ProductID: p.ID(),
		Correction: product.Correction{PackSize: ptrTo("10x15")}, Reason: "typed wrong",
	}

	require.NoError(t, h.Handle(t.Context(), cmd))
	got, err := products.GetByID(t.Context(), tid, p.ID())
	require.NoError(t, err)
	require.Equal(t, "10x15", got.PackSize())
	require.ErrorIs(t, h.Handle(t.Context(), cmd), product.ErrNothingToCorrect)

	cmd.TenantID = newTenantID(t)
	require.ErrorIs(t, h.Handle(t.Context(), cmd), product.ErrNotFound, "another tenant's product is not there")
}
