//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the shared test Postgres.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.
package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

// Enquiries page newest first and stay within their company.
// SQL-contract: ListWebEnquiriesPage keyset order and FORCE RLS on crm.web_enquiries.
func TestWebEnquiryRepository_ListsNewestFirstPerCompany(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	repo := adapters.NewWebEnquiryRepository(pool, pg.NewTransactor(pool))
	w := newManualLeadWorld(t)
	tid := w.tid
	ctx := withTenantCtxFromString(t.Context(), tid.String())
	now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	lead, err := w.create.Handle(ctx, command.CreateLeadCommand{TenantID: tid, Profile: handProfile("+919876500010"), CreatedByMembershipID: uuid.NewString()})
	require.NoError(t, err)
	enquiry := func(at time.Time, existing bool) *webenquiry.Enquiry {
		e, err := webenquiry.New(webenquiry.ID(ids.NewV7().String()), tid, lead, webenquiry.Submission{
			Name: "Asha", Phone: "+919876500010", City: "Pune", Pincode: "411001", Message: "call me", Consent: true,
		}, existing, at)
		require.NoError(t, err)
		return e
	}
	older, newer := enquiry(now, false), enquiry(now.Add(time.Minute), true)
	require.NoError(t, repo.Add(ctx, older))
	require.NoError(t, repo.Add(ctx, newer))

	page, err := repo.ListPage(ctx, tid, pagination.Cursor{}, 1)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	got := page.Items[0]
	require.True(t, newer.ReceivedAt().Equal(got.ReceivedAt()))
	require.Equal(t, newer, webenquiry.UnmarshalFromDB(got.ID(), got.TenantID(), got.LeadID(), got.Submission(), got.ExistingLead(), newer.ReceivedAt()))
	require.True(t, page.HasMore)

	cursor, err := pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListCrmWebEnquiries, tid))
	require.NoError(t, err)
	page, err = repo.ListPage(ctx, tid, cursor, 1)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, older.ID(), page.Items[0].ID())

	other := tenancy.ID(ids.NewV7().String())
	page, err = repo.ListPage(withTenantCtxFromString(t.Context(), other.String()), other, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, page.Items)
}
