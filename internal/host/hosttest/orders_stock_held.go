//go:build integration

package hosttest

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
)

// stockAnswerPools are the pools a running test stack hears Inventory's "held" answer on (startFulfilmentStackWith
// records them).
var stockAnswerPools sync.Map

// ensureStockHeld brings a confirmed order to where it can be packed: with a stack running on the fixture's pool it
// waits for Inventory's answer, without one it records the answer itself.
func EnsureStockHeld(t *testing.T, f HTTPFixture, tok, orderPath string) {
	t.Helper()
	tid := TenantOfToken(t, tok)
	o := TokenOrder{F: f, Owner: RegisteredTenant{TenantID: tid}, OrderID: strings.TrimPrefix(orderPath, "/api/v1/orders/orders/")}
	if _, running := stockAnswerPools.Load(f.Pool); running {
		WaitFor(t, "the order hears its stock is held", func() bool { return o.Stored(t).StockState() == order.StockHeld })
		return
	}
	RecordStockHeld(t, f, tok, orderPath)
}

// recordStockHeld writes the "held" answer on the order itself, whatever Inventory holds.
func RecordStockHeld(t *testing.T, f HTTPFixture, tok, orderPath string) {
	t.Helper()
	tid, orderID := TenantOfToken(t, tok), strings.TrimPrefix(orderPath, "/api/v1/orders/orders/")
	repo := ordersadapters.NewOrderRepository(f.Pool, pg.NewTransactor(f.Pool))
	if err := repo.UpdateByID(tenancy.WithID(t.Context(), tenancy.ID(tid)), tenancy.ID(tid), order.ID(orderID), func(stored *order.Order) (bool, error) {
		ordertest.Held(stored, time.Now())
		return true, nil
	}); err != nil {
		t.Fatalf("record the held stock: %v", err)
	}
}

// RecordAllocations writes the batch Orders was told is held: with [RecordStockHeld] it fakes the whole answer, which an
// invoice needs to list its batches.
func RecordAllocations(t *testing.T, f HTTPFixture, tok, orderPath, productID, batchID string, quantity int64) {
	t.Helper()
	tid, orderID := tenancy.ID(TenantOfToken(t, tok)), strings.TrimPrefix(orderPath, "/api/v1/orders/orders/")
	tx := pg.NewTransactor(f.Pool)
	o, err := ordersadapters.NewOrderRepository(f.Pool, tx).GetByID(tenancy.WithID(t.Context(), tid), tid, order.ID(orderID))
	require.NoError(t, err)
	require.NoError(t, ordersadapters.NewBatchAllocations(f.Pool, tx).ReplaceCurrent(t.Context(), tid, orderID, o.ReservationRequestID(),
		[]command.BatchAllocation{{ProductID: productID, BatchID: batchID, BatchNumber: "FAKED", ExpiryMonth: "2099-12", MRPPaise: 1, Quantity: quantity}},
		memberid.ID(uuid.NewString()), time.Now()))
}
