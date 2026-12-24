package crmleadtest_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
)

// The fake agrees with the adapter on phones (adapters/imported_customer_integration_test.go runs the
// same cases on Postgres): uq_crm_leads_tenant_manual_phone leaves purchased leads out, so an imported
// customer may land with a phone a purchased lead holds, never with one a hand-entered or imported lead
// holds; ListByPhones names the oldest lead of each phone, purchased ones included.

var at = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

const phone = "+919829012345"

func newID() crmlead.ID { return crmlead.ID(uuid.NewString()) }

func purchased(t *testing.T, tid tenancy.ID, mobile string, now time.Time) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.NewFromPurchaseSnapshot(newID(), tid, crmlead.PurchaseSnapshot{
		PurchaseID: uuid.NewString(), PlatformLeadID: uuid.NewString(), ContactName: "Bought Store", MobileE164: mobile,
	}, now)
	require.NoError(t, err)
	_ = l.PullEvents()
	return l
}

func imported(t *testing.T, tid tenancy.ID, name, mobile string) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.NewImported(newID(), tid, crmlead.Profile{ContactName: name, PhoneE164: mobile}, bulkimport.Origin{ImportID: uuid.New(), SourceKey: uuid.NewString()}, uuid.NewString(), uuid.Nil, at)
	require.NoError(t, err)
	return l
}

func TestFakeAddMany_AnImportedCustomerMayShareAPurchasedLeadsPhone(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	tid := tenancy.ID(uuid.NewString())
	bought := purchased(t, tid, phone, at.Add(-time.Hour)) // older: it is the one named
	require.NoError(t, repo.Add(t.Context(), bought))

	c := imported(t, tid, "Sharma Medicals", phone)
	require.NoError(t, repo.AddMany(t.Context(), tid, []*crmlead.CrmLead{c}))

	held, err := repo.ListByPhones(t.Context(), tid, []string{phone})
	require.NoError(t, err)
	require.Equal(t, map[string]crmlead.ID{phone: bought.ID()}, held, "the oldest holder, the purchased lead")
}

func TestFakeAddMany_APhoneAHandEnteredLeadHoldsIsTaken(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	tid := tenancy.ID(uuid.NewString())
	manual, err := crmlead.New(newID(), tid, crmlead.Profile{ContactName: "Held", PhoneE164: phone}, uuid.NewString(), at)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), manual))

	c := imported(t, tid, "Again", phone)
	require.ErrorIs(t, repo.AddMany(t.Context(), tid, []*crmlead.CrmLead{c}), crmlead.ErrPhoneTaken)
	_, err = repo.GetByID(t.Context(), tid, c.ID())
	require.ErrorIs(t, err, crmlead.ErrNotFound)
}

func TestFakeAddMany_TwoImportedCustomersWithOnePhoneAreTaken(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	tid := tenancy.ID(uuid.NewString())
	a, b := imported(t, tid, "First", phone), imported(t, tid, "Second", phone)
	require.ErrorIs(t, repo.AddMany(t.Context(), tid, []*crmlead.CrmLead{a, b}), crmlead.ErrPhoneTaken)
	require.NoError(t, repo.AddMany(t.Context(), tid, []*crmlead.CrmLead{a}))
	require.ErrorIs(t, repo.AddMany(t.Context(), tid, []*crmlead.CrmLead{b}), crmlead.ErrPhoneTaken, "a phone an earlier chunk landed")
}

func TestFakeListByPhones_TheOldestHolderOfEachPhone(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	older := purchased(t, tid, phone, at.Add(-time.Hour))
	newer := purchased(t, tid, phone, at)
	elsewhere := purchased(t, other, "+919829054321", at)
	for _, l := range []*crmlead.CrmLead{newer, older, elsewhere} {
		require.NoError(t, repo.Add(t.Context(), l))
	}
	held, err := repo.ListByPhones(t.Context(), tid, []string{phone, "+919829054321", "", "+919000000000"})
	require.NoError(t, err)
	require.Equal(t, map[string]crmlead.ID{phone: older.ID()}, held, "another company's lead and unknown phones are not named")
}

func TestFakeUpdateByID_AFailedOrDeclinedUpdateChangesNothing(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	tid := tenancy.ID(uuid.NewString())
	l, err := crmlead.New(newID(), tid, crmlead.Profile{ContactName: "Kept", PhoneE164: phone}, uuid.NewString(), at)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), l))
	boom := errors.New("boom")

	require.ErrorIs(t, repo.UpdateByID(t.Context(), tid, l.ID(), func(c *crmlead.CrmLead) (bool, error) {
		require.NoError(t, c.Lose(uuid.NewString(), crmlead.LostOther, "gone", at))
		return true, boom
	}), boom)
	require.NoError(t, repo.UpdateByID(t.Context(), tid, l.ID(), func(c *crmlead.CrmLead) (bool, error) {
		require.NoError(t, c.Lose(uuid.NewString(), crmlead.LostOther, "gone", at))
		return false, nil
	}))
	got, err := repo.GetByID(t.Context(), tid, l.ID())
	require.NoError(t, err)
	require.NotEqual(t, crmlead.StageLost, got.Stage(), "neither attempt was stored")
}

func TestFakeListSorted_ServesTheSortAskedOrSaysItCannot(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	tid := tenancy.ID(uuid.NewString())
	var created []string
	for i := range 3 {
		l, err := crmlead.New(newID(), tid, crmlead.Profile{ContactName: "L", PhoneE164: "+9198000000" + string(rune('1'+i)) + "0"}, uuid.NewString(), at.Add(time.Duration(i)*time.Hour))
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), l))
		created = append(created, l.ID().String())
	}
	asc, err := repo.ListSorted(t.Context(), tid, crmlead.ListFilter{}, listquery.Sort{Key: "created", Dir: listquery.Asc}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	var got []string
	for _, it := range asc.Items {
		got = append(got, it.Lead.ID().String())
	}
	require.Equal(t, created, got, "created:asc is oldest first")

	_, err = repo.ListSorted(t.Context(), tid, crmlead.ListFilter{}, listquery.Sort{Key: "name", Dir: listquery.Asc}, pagination.Cursor{}, 10)
	require.ErrorIs(t, err, crmleadtest.ErrSortNotFaked)
}
