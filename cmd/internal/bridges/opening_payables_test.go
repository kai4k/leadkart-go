package bridges_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// Land is one part of the chunk's transaction: run on its own, a supplier's opening payable would
// commit apart from the chunk's receivables and claims. Without a transaction in ctx it fails closed
// before touching Purchase.
func TestOpeningPayablesBridge_RefusesWithoutATransaction(t *testing.T) {
	t.Parallel()
	_, err := bridges.OpeningPayables{}.Land(t.Context(), tenant.ID(uuid.NewString()), bulkimport.Actor{MembershipID: uuid.New()},
		uuid.NewString(), []orderscommand.SupplierBill{{SupplierID: uuid.NewString(), Kind: "bill", Number: "PB-1",
			BillDate: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), OpenPaise: 100}})
	require.ErrorIs(t, err, pg.ErrNoActiveTx)
}
