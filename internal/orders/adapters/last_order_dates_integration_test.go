//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the permanent test database.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// A customer's last order is its newest confirmed order that was not cancelled: a quotation not yet
// confirmed is no order, and another company's orders are not read.
func TestLastOrderDatesReader(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	ordered, neverOrdered := uuid.NewString(), uuid.NewString()
	day := func(d int) time.Time { return time.Date(2026, 11, d, 10, 0, 0, 0, time.UTC) }
	confirm := func(tid tenancy.ID, lead string, at time.Time, cancel bool) {
		o := seedOrderAt(t, repo, tid, lead, at)
		by := memberid.ID(uuid.NewString())
		require.NoError(t, repo.UpdateByID(tenancy.WithID(t.Context(), tid), tid, o.ID(), func(x *order.Order) (bool, error) {
			if err := x.Confirm(order.ConfirmInput{Actor: by, Now: at, ReservationRequestID: uuid.NewString()}); err != nil {
				return false, err
			}
			if cancel {
				return true, x.Cancel("not wanted", order.MoneyKeepAsAdvance, nil, by, "", at)
			}
			return true, nil
		}))
	}
	confirm(tid, ordered, day(2), false)
	confirm(tid, ordered, day(5), false)
	confirm(tid, ordered, day(9), true)
	confirm(other, ordered, day(20), false)
	seedOrderAt(t, repo, tid, neverOrdered, day(12))

	got, err := adapters.NewLastOrderDatesReader(pool, tx).LastOrderDates(t.Context(), tid, []string{ordered, neverOrdered})

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.True(t, day(5).Equal(got[ordered]), "got %s", got[ordered])
}
