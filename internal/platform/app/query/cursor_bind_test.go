package query_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// requireBound proves a list's next_cursor opens only for its own list and scope: it decodes under its bind, and neither a foreign scope's
// bind, a foreign list's bind nor an unbound decode opens it (a cursor is never replayable across scope).
func requireBound(t *testing.T, next string, sort listquery.Sort, kind pagination.ValueKind, own string, foreign ...string) {
	t.Helper()
	require.NotEmpty(t, next)
	_, err := pagination.DecodeBound(next, own, sort.String(), kind)
	require.NoError(t, err, "the list's own cursor opens under its own bind")
	for _, f := range foreign {
		_, err = pagination.DecodeBound(next, f, sort.String(), kind)
		require.Error(t, err, "refused under %q", f)
	}
	_, err = pagination.DecodeFor(next, sort.String(), kind)
	require.Error(t, err, "an unbound decode refuses a bound cursor")
}

func TestCursors_EveryMarketplaceListBindsItsListAndScope(t *testing.T) {
	t.Parallel()
	mine, other := platformlead.TenantID(ids.NewV7().String()), platformlead.TenantID(ids.NewV7().String())
	wallet, walletOther := leadaccount.TenantID(mine.String()), leadaccount.TenantID(other.String())
	member := unverifiedcontact.MembershipID(ids.NewV7().String())

	t.Run("browse", func(t *testing.T) {
		t.Parallel()
		sort := listquery.Sort{Key: query.SortLastVerifiedAt, Dir: listquery.Desc}
		p, err := query.NewBrowseMarketplaceHandler(&platformtest.FakeMarketplace{Leads: browseLeads(3)}, qNow).Handle(t.Context(),
			query.BrowseMarketplaceQuery{TenantID: mine, Sort: sort, PageSize: 1})
		require.NoError(t, err)
		requireBound(t, p.NextCursor, sort, pagination.ValueTime, query.MarketplaceLeadsCursorBind(mine),
			query.MarketplaceLeadsCursorBind(other), query.PurchasesCursorBind(mine, nil))
	})
	t.Run("purchases", func(t *testing.T) {
		t.Parallel()
		sort := listquery.Sort{Key: query.SortPurchasedAt, Dir: listquery.Desc}
		recs := []query.PurchaseRecord{
			purchaseRec("00000000-0000-7000-8000-000000000001", platformlead.PurchaseConfirmed, qNow()),
			purchaseRec("00000000-0000-7000-8000-000000000002", platformlead.PurchaseConfirmed, qNow().Add(-1)),
		}
		p, err := query.NewListPurchasesHandler(&platformtest.FakePurchases{Records: recs}, qNow).Handle(t.Context(),
			query.ListPurchasesQuery{TenantID: mine, OnlyMember: &member, Sort: sort, PageSize: 1})
		require.NoError(t, err)
		requireBound(t, p.NextCursor, sort, pagination.ValueTime, query.PurchasesCursorBind(mine, &member),
			query.PurchasesCursorBind(other, &member), query.PurchasesCursorBind(mine, nil), query.MarketplaceLeadsCursorBind(mine))
	})
	t.Run("wallet entries", func(t *testing.T) {
		t.Parallel()
		sort := listquery.Sort{Key: query.SortAt, Dir: listquery.Desc}
		e := &platformtest.FakeWalletEntries{Entries: []query.WalletEntry{
			{ID: "00000000-0000-7000-8000-000000000001", Kind: "charge", At: qNow()},
			{ID: "00000000-0000-7000-8000-000000000002", Kind: "charge", At: qNow().Add(-1)},
		}}
		p, err := query.NewListWalletEntriesHandler(e).Handle(t.Context(), query.ListWalletEntriesQuery{TenantID: wallet, Sort: sort, PageSize: 1})
		require.NoError(t, err)
		requireBound(t, p.NextCursor, sort, pagination.ValueTime, query.WalletEntriesCursorBind(wallet),
			query.WalletEntriesCursorBind(walletOther), query.PurchasesCursorBind(mine, nil))
	})
	t.Run("contact calls", func(t *testing.T) {
		t.Parallel()
		sort := query.ContactCallSortNewest
		contact, otherContact := unverifiedcontact.ID(ids.NewV7().String()), unverifiedcontact.ID(ids.NewV7().String())
		f := &fakeContacts{calls: []query.ContactCall{{ID: "00000000-0000-7000-8000-000000000001", LoggedAt: qNow()}, {ID: "00000000-0000-7000-8000-000000000002", LoggedAt: qNow().Add(-1)}}}
		p, err := query.NewListContactCallsHandler(f).Handle(t.Context(), query.ListContactCallsQuery{ContactID: contact, Sort: sort, PageSize: 1})
		require.NoError(t, err)
		requireBound(t, p.NextCursor, sort, pagination.ValueTime, query.ContactCallsCursorBind(contact),
			query.ContactCallsCursorBind(otherContact), query.UploadsCursorBind)
	})
	t.Run("entitlements", func(t *testing.T) {
		t.Parallel()
		sort := listquery.Sort{Key: "allowance_used", Dir: listquery.Desc}
		rows := []query.EntitlementView{{TenantID: ids.NewV7().String(), AllowanceUsed: 3}, {TenantID: ids.NewV7().String(), AllowanceUsed: 2}}
		p, err := query.NewListEntitlementsHandler(fakeEntitlementReader{rows: rows}, entitlementNow).Handle(t.Context(), query.ListEntitlementsQuery{Sort: sort, PageSize: 1})
		require.NoError(t, err)
		requireBound(t, p.NextCursor, sort, pagination.ValueNum, query.EntitlementsCursorBind, query.UploadsCursorBind, query.ContactsCursorBind)
	})
}
