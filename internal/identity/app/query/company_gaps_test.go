package query_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

func TestCompanyGaps_ARecordWithoutAGSTINHasGaps(t *testing.T) {
	t.Parallel()
	tn := newTenant(t, testTenantID, testTenantSlugStr)
	got, err := query.NewCompanyGapsHandler(companiesWith(t, tn), companylicencetest.NewFakeRepository(), licenceClock).Handle(t.Context(), query.CompanyGapsQuery{TenantID: tn.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if want := completeness.Fields(tn.MissingFields(false)); len(got) == 0 || !slices.Equal(completeness.Fields(got), want) {
		t.Fatalf("got %v, want the tenant's own %v", got, want)
	}
}

func TestCompanyGaps_DrugLicenceGapFollowsValidLicences(t *testing.T) {
	t.Parallel()
	tn := newTenant(t, testTenantID, testTenantSlugStr)
	licences := companylicencetest.NewFakeRepository()
	gaps := query.NewCompanyGapsHandler(companiesWith(t, tn), licences, licenceClock)
	has := func() bool {
		t.Helper()
		got, err := gaps.Handle(t.Context(), query.CompanyGapsQuery{TenantID: tn.ID()})
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(completeness.Fields(got), "drug_licence")
	}
	add := func(number string, from, to time.Time) {
		t.Helper()
		l, err := companylicence.New(companylicence.ID(uuid.NewString()), tn.ID(), companylicence.Fields{
			Forms: []string{"20B"}, Number: number, IssuingStateCode: "27", ValidFrom: from, ValidTo: &to,
		}, companylicence.Author{MembershipID: membership.ID("01890000-0000-7000-8000-000000000001")}, licenceClock())
		if err != nil {
			t.Fatal(err)
		}
		if err := licences.Add(t.Context(), l); err != nil {
			t.Fatal(err)
		}
	}
	today := companylicence.BusinessDay(licenceClock())

	if !has() {
		t.Fatal("no licence: want the gap")
	}
	add("MH-EXPIRED-1", today.AddDate(-5, 0, 0), today.AddDate(0, 0, -1))
	if !has() {
		t.Fatal("only an expired licence: want the gap")
	}
	add("MH-CURRENT-1", today.AddDate(-1, 0, 0), today)
	if has() {
		t.Fatal("a licence in force on its last day: want no gap")
	}
}
