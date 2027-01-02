package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
)

type listRates struct{ on *time.Time }

func (r listRates) RatesInForce(_ context.Context, _ tenancy.ID, _ string, _ []string, on time.Time) (pricelist.InForce, error) {
	*r.on = on
	return pricelist.InForce{Rates: map[string]pricelist.Rate{"p1": {RatePaise: 11000}}}, nil
}

// The rates a quotation to the customer will be priced at today: only what a price list names, only for a
// customer the caller sees.
func TestApplicableRates(t *testing.T) {
	t.Parallel()
	var on time.Time
	now := func() time.Time { return time.Date(2027, 1, 3, 20, 0, 0, 0, time.UTC) }
	leads := &leadsFake{assignee: map[string]string{"l1": scopeMe}}
	h := query.NewApplicableRatesHandler(listRates{on: &on}, leads, fixedPolicy{offset: 330}, now)
	q := query.ApplicableRatesQuery{TenantID: scopeTenant, CustomerLeadID: "l1", ProductIDs: []string{"p1", "p2"},
		Scope: scopeOf(t, leadscope.Input{MembershipID: scopeMe})}

	rates, err := h.Handle(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, map[string]int64{"p1": 11000}, rates)
	require.Equal(t, "2027-01-04", on.Format(time.DateOnly), "the company's business day")

	q.Scope = leadscope.Scope{}
	rates, err = h.Handle(t.Context(), q)
	require.NoError(t, err)
	require.Empty(t, rates)
}
