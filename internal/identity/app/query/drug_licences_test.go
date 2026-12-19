package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestDrugLicences_StatusAndValidOnADay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := companylicencetest.NewFakeRepository()
	tid := tenant.ID(uuid.NewString())
	// 20:00 UTC on 30 April is already 1 May in India.
	now := time.Date(2026, 4, 30, 20, 0, 0, 0, time.UTC)
	date := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }
	add := func(number string, to time.Time, active bool) {
		l, err := companylicence.New(companylicence.ID(uuid.NewString()), tid, companylicence.Fields{
			Forms: []string{"20B"}, Number: number, IssuingStateCode: "27", ValidFrom: date(1, 1), ValidTo: &to,
		}, companylicence.Author{MembershipID: membership.ID(uuid.NewString())}, now)
		require.NoError(t, err)
		if !active {
			l.Deactivate(now)
		}
		require.NoError(t, repo.Add(ctx, l))
	}
	add("MH-20B-00001", date(5, 1), true)
	add("MH-20B-00002", date(4, 30), true)
	add("MH-20B-00003", date(12, 31), false)

	all, err := query.NewCompanyLicencesHandler(repo, func() time.Time { return now }).Handle(ctx, query.CompanyLicencesQuery{TenantID: tid})
	require.NoError(t, err)
	require.Len(t, all, 3)
	require.Equal(t, []string{query.LicenceActive, query.LicenceExpired, query.LicenceInactive},
		[]string{all[0].Status, all[1].Status, all[2].Status})

	valid, err := query.NewValidLicencesHandler(repo).Handle(ctx, query.ValidLicencesQuery{TenantID: tid, Day: date(4, 30)})
	require.NoError(t, err)
	require.Len(t, valid, 2)
	require.Equal(t, "MH-20B-00001", valid[0].Number)
}

// licenceClock is the clock of the query tests that care only about which day it is.
func licenceClock() time.Time { return time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC) }

// licensedCompany is a licence list holding one licence in force on the test clock's day.
func licensedCompany(t *testing.T, tid tenant.ID) *companylicencetest.FakeRepository {
	t.Helper()
	l, err := companylicence.New(companylicence.ID(uuid.NewString()), tid, companylicence.Fields{
		Forms: []string{"20B", "21B"}, Number: "KA-BLR-20B-12345", IssuingStateCode: "29",
		ValidFrom: companylicence.BusinessDay(licenceClock()).AddDate(-1, 0, 0),
	}, companylicence.Author{MembershipID: membership.ID("01890000-0000-7000-8000-000000000001")}, licenceClock())
	if err != nil {
		t.Fatal(err)
	}
	licences := companylicencetest.NewFakeRepository()
	if err := licences.Add(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	return licences
}
