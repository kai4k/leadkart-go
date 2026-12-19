package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
)

type slipRows struct{ n int }

func (s slipRows) ListPage(_ context.Context, _ tenant.ID, _ query.DepositSlipFilter, _ pagination.Cursor, limit int) ([]query.DepositSlipView, error) {
	out := make([]query.DepositSlipView, 0, min(s.n, limit))
	for range min(s.n, limit) {
		out = append(out, query.DepositSlipView{ID: uuid.NewString(), CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)})
	}
	return out, nil
}

func (slipRows) Cheques(context.Context, tenant.ID, depositslip.ID) ([]query.DepositSlipChequeView, error) {
	return nil, nil
}

// noPolicy is never read: these pages ask for no date.
type noPolicy struct{ query.PolicyReader }

type noSlips struct{}

func (noSlips) GetByID(context.Context, tenant.ID, depositslip.ID) (*depositslip.Slip, error) {
	return nil, depositslip.ErrNotFound
}

func TestListDepositSlipsPage_OneRowMoreMeansMore(t *testing.T) {
	t.Parallel()
	h := query.NewListDepositSlipsPageHandler(slipRows{n: 100}, noPolicy{})

	page, err := h.Handle(t.Context(), query.ListDepositSlipsPageQuery{TenantID: "t-1", PageSize: 2})
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.True(t, page.HasMore)
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersDepositSlips, "t-1"), "date:desc", pagination.ValueTime)

	page, err = query.NewListDepositSlipsPageHandler(slipRows{n: 0}, noPolicy{}).Handle(t.Context(), query.ListDepositSlipsPageQuery{TenantID: "t-1"})
	require.NoError(t, err)
	require.NotNil(t, page.Items, "an empty page is an empty list, not null")
	require.False(t, page.HasMore)

	_, err = h.Handle(t.Context(), query.ListDepositSlipsPageQuery{})
	require.Error(t, err, "a tenant is required")
}

func TestGetDepositSlip_UnknownSlipIsNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewGetDepositSlipHandler(noSlips{}, slipRows{})

	_, err := h.Handle(t.Context(), query.GetDepositSlipQuery{TenantID: "t-1", SlipID: "s-1"})
	require.ErrorIs(t, err, depositslip.ErrNotFound)
}
