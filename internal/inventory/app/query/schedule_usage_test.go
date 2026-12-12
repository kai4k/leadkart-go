package query_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

type usageFake struct {
	n   int64
	err error
}

func (f usageFake) CountWithAnyClass(context.Context, tenant.ID) (int64, error) { return f.n, f.err }

func TestScheduleUsage_CountsProductsWithAnyClass(t *testing.T) {
	t.Parallel()
	h := query.NewScheduleUsageHandler(usageFake{n: 3})
	n, err := h.Handle(t.Context(), query.ScheduleUsageQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.EqualValues(t, 3, n)
	_, err = h.Handle(t.Context(), query.ScheduleUsageQuery{})
	require.Error(t, err)
	boom := errors.New("boom")
	_, err = query.NewScheduleUsageHandler(usageFake{err: boom}).ProductsWithAnyClass(t.Context(), "t1")
	require.ErrorIs(t, err, boom)
}
