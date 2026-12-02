package query

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func orderRow(kind string, flag string, paise int64) Row {
	r := Row{ID: kind, Kind: kind}
	if flag != "" {
		r.Flag = &flag
	}
	if paise != 0 {
		r.AmountPaise = &paise
	}
	return r
}

func kindsOfRows(rows []Row) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Kind)
	}
	return out
}

func TestSortTodayByUrgency_OverdueThenAtRiskThenMoneyThenTheRest(t *testing.T) {
	t.Parallel()
	rows := []Row{
		orderRow(todayPermissions, "", 0),
		orderRow(todayChequesBounced, "", 90000),
		orderRow(todayBatchExpiring, "expiring", 0),
		orderRow(todayOverdueCollect, "overdue", 5000),
		orderRow(todayLateDeliveries, "late", 0),
		orderRow(todayWaitInvoice, flagOver24h, 0),
		orderRow(todayChequeNotices, "overdue", 0),
		orderRow(todayBatchesHeld, "held", 0),
	}
	sortTodayByUrgency(rows)
	require.Equal(t, []string{
		todayOverdueCollect, todayChequeNotices, // overdue: the larger amount first
		todayBatchExpiring, todayLateDeliveries, todayWaitInvoice, // at risk: Home order on equal money
		todayChequesBounced,                // money, no flag
		todayPermissions, todayBatchesHeld, // the rest, Home order
	}, kindsOfRows(rows))
}

func TestSortTodayByUrgency_TiesKeepTheHomeOrder_AndAreDeterministic(t *testing.T) {
	t.Parallel()
	build := func() []Row {
		return []Row{
			orderRow(todayChequesToDeposit, "", 100), orderRow(todayChequesBounced, "", 100),
			orderRow(todayFollowUps, "", 0), orderRow(todayTargetsToSet, "", 0),
		}
	}
	first := build()
	sortTodayByUrgency(first)
	require.Equal(t, []string{todayChequesToDeposit, todayChequesBounced, todayFollowUps, todayTargetsToSet}, kindsOfRows(first))
	for range 20 {
		again := build()
		sortTodayByUrgency(again)
		require.Equal(t, first, again)
	}
}

func TestTodayTier_ByFlagThenAmount(t *testing.T) {
	t.Parallel()
	require.Equal(t, todayTierOverdue, todayTier(orderRow("k", "overdue", 0)))
	require.Equal(t, todayTierAtRisk, todayTier(orderRow("k", "late", 7)), "a flag outranks money")
	require.Equal(t, todayTierMoney, todayTier(orderRow("k", "", 7)))
	require.Equal(t, todayTierRest, todayTier(orderRow("k", "held", 0)))
}
