package query

import (
	"os"
	"regexp"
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
		orderRow(todayBatchExpiring, flagExpiring, 0),
		orderRow(todayOverdueCollect, flagOverdue, 5000),
		orderRow(todayLateDeliveries, flagLate, 0),
		orderRow(todayWaitInvoice, flagOver24h, 0),
		orderRow(todayChequeNotices, flagOverdue, 0),
		orderRow(todayBatchesHeld, flagHeld, 0),
	}
	sortTodayByUrgency(rows)
	require.Equal(t, []string{
		todayOverdueCollect, todayChequeNotices, // overdue: the larger amount first
		todayBatchExpiring, todayLateDeliveries, todayWaitInvoice, // at risk: Home order on equal money
		todayChequesBounced,                // money, no flag
		todayPermissions, todayBatchesHeld, // the rest, Home order
	}, kindsOfRows(rows))
}

func TestTodayTier_ByFlagThenAmount(t *testing.T) {
	t.Parallel()
	require.Equal(t, todayTierOverdue, todayTier(orderRow("k", flagOverdue, 0)))
	require.Equal(t, todayTierOverdue, todayTier(orderRow("k", flagExpired, 0)), "an expired batch is already past: red")
	require.Equal(t, todayTierAtRisk, todayTier(orderRow("k", flagLate, 7)), "a flag outranks money")
	require.Equal(t, todayTierMoney, todayTier(orderRow("k", "", 7)))
	require.Equal(t, todayTierRest, todayTier(orderRow("k", flagHeld, 0)))
}

// GOR-M2: every flag the Home sets has its tier, and no flag is set as a bare string, so a typo or a
// renamed flag cannot drop a row into the bottom tier unnoticed.
func TestTodayTier_EveryFlagHasItsTier(t *testing.T) {
	t.Parallel()
	for flag, want := range map[string]int{
		flagOverdue: todayTierOverdue, flagExpired: todayTierOverdue,
		flagLate: todayTierAtRisk, flagOver24h: todayTierAtRisk, flagExpiring: todayTierAtRisk,
		flagHeld: todayTierRest, flagLow: todayTierRest,
	} {
		got, ok := todayFlagTier[flag]
		require.True(t, ok, "flag %q has no tier", flag)
		require.Equal(t, want, got, flag)
	}
	require.Len(t, todayFlagTier, 7, "a flag was added: give it its tier in this test")
	literal := regexp.MustCompile(`Flag(?:, [^=]*)?\s*(?:=|:)\s*new\("`)
	for _, file := range []string{"campus.go", "compose.go"} {
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Empty(t, literal.FindAllString(string(src), -1), "%s sets a flag from a bare string; use the flag constants", file)
	}
}
