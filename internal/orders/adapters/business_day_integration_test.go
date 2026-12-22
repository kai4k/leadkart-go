//go:build integration

// arch-test:no-timeout-needed — per-test clone database; one order and one payment.
// arch-test:sql-contract — the Home collections (home_facts.sql) and the orders list's placed-date
//   filter (orders.sql) put one instant on the same business day, on real Postgres under RLS.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// noLeadSource is the lead source of a whole-company caller: it is never asked.
type noLeadSource struct{}

func (noLeadSource) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	panic("the whole company resolves no lead")
}

func (noLeadSource) AssigneeOf(context.Context, tenancy.ID, string) (string, bool, error) {
	panic("the whole company resolves no lead")
}

var _ query.LeadSource = noLeadSource{}

// Integration todo 2 (RG1-I5 x RW2-3): one business-day conversion. A payment received and an order
// placed at the same instant, 20:00 UTC on the 23rd (01:30 on the 24th at the default +05:30), fall
// on the same business day in the Home's collections and in the orders list's placed-date filter,
// the day expiry.BusinessDay names, both through expiry.DayStart.
func TestBusinessDay_APaymentAndAnOrderAtTheSameInstantShareTheirDay(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid := tenant.ID(uuid.NewString())
	at := time.Date(2026, 11, 23, 20, 0, 0, 0, time.UTC)
	o := seedOrderAt(t, adapters.NewOrderRepository(pool, tx), tid, uuid.NewString(), at)
	addPayment(t, adapters.NewPaymentRepository(pool, tx), tid, o.ID().String(), payment.KindFull, 100, at)
	const offset = 330 // commercepolicy.Initial(): no stored policy
	day := expiry.BusinessDay(at, offset)
	require.Equal(t, "2026-11-24", day.Format(time.DateOnly))

	collected, err := adapters.NewHomeFacts(pool, tx).CollectedByDay(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{},
		expiry.DayStart(day.AddDate(0, 0, -3), offset), expiry.DayStart(day.AddDate(0, 0, 3), offset), offset)
	require.NoError(t, err)
	require.Equal(t, []homefacts.DayAmount{{Date: day.Format(time.DateOnly), Paise: 100}}, collected, "the Home collects it on the 24th")

	list := query.NewListOrdersPageHandler(adapters.NewOrderReader(pool, tx), noLeadSource{}, query.WithPolicy(adapters.NewPolicyReplicaRepository(pool, tx)))
	placedOn := func(d time.Time) []string {
		page, lerr := list.Handle(t.Context(), query.ListOrdersPageQuery{
			TenantID: tid, PageSize: 10, Scope: leadscope.All(), Placed: query.PlacedDays{From: &d, To: &d},
		})
		require.NoError(t, lerr)
		out := []string{}
		for _, v := range page.Items {
			out = append(out, v.ID)
		}
		return out
	}
	require.Equal(t, []string{o.ID().String()}, placedOn(day), "the list finds it placed on the 24th")
	require.Empty(t, placedOn(day.AddDate(0, 0, -1)), "and not on the UTC date, the 23rd")
}
