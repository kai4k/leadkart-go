package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

func chequeKinds(s query.Summary) map[string]query.Row {
	out := map[string]query.Row{}
	if s.Widgets.Today == nil {
		return out
	}
	for _, r := range s.Widgets.Today.Items {
		out[r.Kind] = r
	}
	return out
}

func TestCheques_TheWidgetIsTheAccountsCountersAndNothingElse(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
		ToDeposit: homefacts.ChequeTotal{Count: 4, Paise: 9500000}, PostDated7d: homefacts.ChequeTotal{Count: 2, Paise: 1200000},
		InClearing: homefacts.ChequeTotal{Count: 3, Paise: 4000000}, BouncedOpen: homefacts.ChequeTotal{Count: 1, Paise: 500000},
	}}
	s := ask(t, o, &fakeLeads{}, query.KindAccounts, "orders.payments.read")
	require.Equal(t, &query.Cheques{
		ToDeposit: query.ChequeTotal{Count: 4, Paise: 9500000}, PostDated7d: query.ChequeTotal{Count: 2, Paise: 1200000},
		InClearing: query.ChequeTotal{Count: 3, Paise: 4000000}, BouncedOpen: query.ChequeTotal{Count: 1, Paise: 500000},
	}, s.Widgets.Cheques)

	require.Nil(t, ask(t, o, &fakeLeads{}, query.KindAccounts).Widgets.Cheques, "no payments permission, absent")
	require.Nil(t, ask(t, o, &fakeLeads{}, query.KindRep, "orders.payments.read").Widgets.Cheques, "the rep Home has no cheque widget")
}

func TestCheques_ToDepositRow_AmberAfterTwoDays_RedNearStale(t *testing.T) {
	t.Parallel()
	today := expiry.BusinessDay(now, 330)
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sharma Medicos", City: "Pune"}}}
	cases := []struct {
		name     string
		dated    time.Time
		wantFlag string
	}{
		{"dated today", today, ""},
		{"two days past is still on time", today.AddDate(0, 0, -2), ""},
		{"three days past is amber", today.AddDate(0, 0, -3), "late"},
		{"inside a week of going stale is red", today.AddDate(0, -3, 5), "overdue"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
				ToDeposit: homefacts.ChequeTotal{Count: 4, Paise: 9500000},
				FirstToDeposit: &homefacts.ChequeRow{ID: "c1", CustomerLeadID: "l1", Number: "004521", DraweeBank: "HDFC Bank",
					ChequeDate: tc.dated, StaleOn: tc.dated.AddDate(0, 3, 0), AmountPaise: 2000000},
			}}
			row, ok := chequeKinds(ask(t, o, l, query.KindAccounts, "orders.payments.read"))["cheques_to_deposit"]
			require.True(t, ok)
			require.Equal(t, "c1", row.ID)
			require.EqualValues(t, 9500000, *row.AmountPaise, "the row carries the total to deposit")
			require.EqualValues(t, 4, *row.Subject.Items)
			require.Equal(t, "Sharma Medicos", row.Subject.Name)
			require.Equal(t, "004521", row.Subject.Ref)
			if tc.wantFlag == "" {
				require.Nil(t, row.Flag)
			} else {
				require.NotNil(t, row.Flag)
				require.Equal(t, tc.wantFlag, *row.Flag)
			}
		})
	}
}

func TestCheques_NoticeRow_CountsDaysLeftAndGoesRedOncePast(t *testing.T) {
	t.Parallel()
	today := expiry.BusinessDay(now, 330)
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sharma Medicos"}}}
	for _, tc := range []struct {
		name     string
		due      time.Time
		wantDays int64
		wantFlag string
	}{
		{"plenty of time", today.AddDate(0, 0, 20), 20, ""},
		{"within five days is amber", today.AddDate(0, 0, 5), 5, "late"},
		{"past the thirty days is red", today.AddDate(0, 0, -2), -2, "overdue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
				BouncedOpen: homefacts.ChequeTotal{Count: 2, Paise: 100}, NoticesDue: 2,
				FirstNoticeDue: &homefacts.NoticeRow{ChequeID: "c9", CustomerLeadID: "l1", Number: "004599", NoticeDueBy: tc.due},
			}}
			row, ok := chequeKinds(ask(t, o, l, query.KindOwner, "orders.payments.read"))["cheque_notices_due"]
			require.True(t, ok)
			require.Equal(t, tc.wantDays, *row.Subject.Days)
			require.EqualValues(t, 2, *row.Subject.Items)
			if tc.wantFlag == "" {
				require.Nil(t, row.Flag)
			} else {
				require.Equal(t, tc.wantFlag, *row.Flag)
			}
		})
	}
}

// The owner Home says how many bounced cheques are open and what they add up to, on the latest one; a
// count is neutral, so it carries no flag; the Accounts Home has the notices row instead (RCV-M11).
func TestCheques_OwnerSeesTheOpenBounces(t *testing.T) {
	t.Parallel()
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sharma Medicos"}}}
	o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
		BouncedOpen:   homefacts.ChequeTotal{Count: 3, Paise: 750000},
		LatestBounced: &homefacts.ChequeRow{ID: "c7", CustomerLeadID: "l1", Number: "004577", DraweeBank: "ICICI Bank", AmountPaise: 250000},
	}}
	row, ok := chequeKinds(ask(t, o, l, query.KindOwner, "orders.payments.read"))["cheques_bounced"]
	require.True(t, ok)
	require.Equal(t, "c7", row.ID)
	require.EqualValues(t, 3, *row.Subject.Items)
	require.EqualValues(t, 750000, *row.AmountPaise)
	require.Equal(t, "Sharma Medicos", row.Subject.Name)
	require.Nil(t, row.Flag, "a count is neutral")
	_, onAccounts := chequeKinds(ask(t, o, l, query.KindAccounts, "orders.payments.read"))["cheques_bounced"]
	require.False(t, onAccounts)
	_, without := chequeKinds(ask(t, o, l, query.KindOwner))["cheques_bounced"]
	require.False(t, without, "no payments permission, absent")
}

// GOR-M3: two rows of one tier and one amount keep the order the Home lists its kinds in (the owner
// Home lists cheques to deposit before bounced cheques), through the whole Today build.
func TestToday_EqualTierAndAmountKeepTheHomeOrder(t *testing.T) {
	t.Parallel()
	today := expiry.BusinessDay(now, 330)
	l := &fakeLeads{names: leadNames{"l1": {Name: "Sharma Medicos"}}}
	o := &fakeOrders{offset: 330, cheques: homefacts.Cheques{
		ToDeposit: homefacts.ChequeTotal{Count: 1, Paise: 500000},
		FirstToDeposit: &homefacts.ChequeRow{ID: "c1", CustomerLeadID: "l1", Number: "004521", DraweeBank: "HDFC Bank",
			ChequeDate: today, StaleOn: today.AddDate(0, 3, 0), AmountPaise: 500000},
		BouncedOpen:   homefacts.ChequeTotal{Count: 1, Paise: 500000},
		LatestBounced: &homefacts.ChequeRow{ID: "c7", CustomerLeadID: "l1", Number: "004577", DraweeBank: "ICICI Bank", AmountPaise: 500000},
	}}
	s := ask(t, o, l, query.KindOwner, "orders.payments.read")
	require.NotNil(t, s.Widgets.Today)
	var kinds []string
	for _, r := range s.Widgets.Today.Items {
		kinds = append(kinds, r.Kind)
	}
	require.Equal(t, []string{"cheques_to_deposit", "cheques_bounced"}, kinds)
}

func TestCheques_NothingToDoSendsNoKind(t *testing.T) {
	t.Parallel()
	o := &fakeOrders{offset: 330}
	require.Empty(t, chequeKinds(ask(t, o, &fakeLeads{}, query.KindAccounts, "orders.payments.read")))
}
