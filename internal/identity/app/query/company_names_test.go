package query_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
)

// fakeCompanies is a [query.CompanyNamer] over fixed companies; it records every ask so a test
// can prove a page costs one lookup.
type fakeCompanies struct {
	byID map[tenancy.ID]query.CompanyRef
	asks [][]tenancy.ID
	err  error
}

func (f *fakeCompanies) Companies(_ context.Context, ids []tenancy.ID) ([]query.CompanyRef, error) {
	f.asks = append(f.asks, ids)
	var out []query.CompanyRef
	for _, id := range ids {
		if c, ok := f.byID[id]; ok {
			out = append(out, c)
		}
	}
	return out, f.err
}

// RW3-1: the platform trail names the company on each row, one lookup for the page; a company the
// directory does not know stays unnamed (the id is still on the row).
func TestListPlatformAccess_NamesTheCompaniesInOneLookup(t *testing.T) {
	t.Parallel()
	a, b, gone := uuid.New(), uuid.New(), uuid.New()
	reader := &fakeAuditReader{accessEntries: []audit.Entry{
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, TenantID: a, OccurredAtUTC: auditAt, Stored: []byte(`{}`)},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeWrite, TenantID: a, OccurredAtUTC: auditAt, Stored: []byte(`{}`)},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, TenantID: b, OccurredAtUTC: auditAt, Stored: []byte(`{}`)},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, TenantID: gone, OccurredAtUTC: auditAt, Stored: []byte(`{}`)},
	}}
	companies := &fakeCompanies{byID: map[tenancy.ID]query.CompanyRef{
		tenancy.ID(a.String()): {ID: tenancy.ID(a.String()), Slug: "acme", DisplayName: "Acme Pharma"},
		tenancy.ID(b.String()): {ID: tenancy.ID(b.String()), Slug: "bolt", DisplayName: "Bolt Labs"},
	}}
	page, err := query.NewListPlatformAccessHandler(reader, query.WithCompanies(companies)).Handle(t.Context(), query.ListPlatformAccessQuery{})
	require.NoError(t, err)
	require.Len(t, companies.asks, 1, "one lookup for the page")
	require.Len(t, companies.asks[0], 3, "each company once")
	require.Equal(t, []string{"Acme Pharma", "Acme Pharma", "Bolt Labs", ""},
		[]string{page.Items[0].TenantDisplayName, page.Items[1].TenantDisplayName, page.Items[2].TenantDisplayName, page.Items[3].TenantDisplayName})
}

func TestListPlatformAccess_CompanyLookupFailureFailsTheRead(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	reader := &fakeAuditReader{accessEntries: []audit.Entry{
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, TenantID: uuid.New(), OccurredAtUTC: auditAt, Stored: []byte(`{}`)},
	}}
	_, err := query.NewListPlatformAccessHandler(reader, query.WithCompanies(&fakeCompanies{err: boom})).Handle(t.Context(), query.ListPlatformAccessQuery{})
	require.ErrorIs(t, err, boom)
}

// RW3-1: each membership row carries its company's name and slug, one lookup for the person.
func TestListPersonMemberships_NamesTheCompaniesInOneLookup(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	tnA, tnB := testTenantID, tenancy.ID("99999999-9999-9999-9999-999999999999")
	m1 := newMembership(t, memberid.ID("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"), p.ID(), tnA)
	m2 := newMembership(t, memberid.ID("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"), p.ID(), tnB)
	require.NoError(t, m2.MarkLeft("seed for test", membership.HandoverPlan{}, testNow))
	persons := persontest.NewFakeRepository()
	require.NoError(t, persons.Add(t.Context(), p))
	mems := membershiptest.NewFakeRepository()
	require.NoError(t, mems.Add(t.Context(), m1))
	require.NoError(t, mems.Add(t.Context(), m2))
	companies := &fakeCompanies{byID: map[tenancy.ID]query.CompanyRef{
		tnA: {ID: tnA, Slug: "acme", DisplayName: "Acme Pharma"},
		tnB: {ID: tnB, Slug: "bolt", DisplayName: "Bolt Labs"},
	}}

	got, err := query.NewListPersonMembershipsHandler(mems, persons, query.WithCompanies(companies)).
		Handle(t.Context(), query.ListPersonMembershipsQuery{PersonID: p.ID()})
	require.NoError(t, err)
	require.Len(t, companies.asks, 1)
	names := map[string][2]string{}
	for _, v := range got {
		names[v.TenantID] = [2]string{v.TenantDisplayName, v.TenantSlug}
	}
	require.Equal(t, map[string][2]string{tnA.String(): {"Acme Pharma", "acme"}, tnB.String(): {"Bolt Labs", "bolt"}}, names)
}
