package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// callsTwo answers two calls of any contact, newest first.
type callsTwo struct{ contactsOver }

func (callsTwo) ListContactCalls(_ context.Context, _ unverifiedcontact.ID, _ listquery.Sort, _ pagination.Cursor, _ int) ([]query.ContactCall, error) {
	return []query.ContactCall{
		{ID: "01a285f2-17a8-7b55-a0a4-415d907a57c1", Outcome: "no_answer", LoggedAt: browseNow},
		{ID: "01a285f2-17a8-7b55-a0a4-415d907a57c2", Outcome: "no_answer", LoggedAt: browseNow.Add(-time.Hour)},
	}, nil
}

// A cursor opens only for the list and the scope that issued it, on every marketplace list (L1): the real next_cursor of one
// company's (or contact's) page is 400 invalid_cursor for another company (another contact), and for a cursor of another list that
// carries the same sort key. Browse has its own test of the same.
func TestCursors_AreBoundToTheirScopeAndListOnEveryList(t *testing.T) {
	t.Parallel()
	company := tenantClaims([]string{permission.IdentityPermissions.Marketplace.Purchases.Read, permission.IdentityPermissions.Marketplace.Wallet.Read})
	staff := platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage})
	contactA, contactB := ids.NewV7().String(), ids.NewV7().String()
	build := func(t *testing.T) app.Application {
		t.Helper()
		sealPlatformSpecs(t)
		a, _, _ := buildApp(t)
		p := &platformtest.FakePurchases{}
		p.Records = []query.PurchaseRecord{record(purchaseA, "confirmed", browseNow), record(purchaseB, "confirmed", browseNow.Add(-time.Hour))}
		a.Queries.ListPurchases = query.NewListPurchasesHandler(p, func() time.Time { return browseNow })
		w := &platformtest.FakeWalletEntries{}
		w.Entries = []query.WalletEntry{
			{ID: "01a285f2-17a8-7b55-a0a4-415d907a57e1", Kind: "complimentary_use", PurchaseID: purchaseA, At: browseNow},
			{ID: "01a285f2-17a8-7b55-a0a4-415d907a57e2", Kind: "complimentary_use", PurchaseID: purchaseB, At: browseNow.Add(-time.Hour)},
		}
		a.Queries.ListWalletEntries = query.NewListWalletEntriesHandler(w)
		a.Queries.ListContactCalls = query.NewListContactCallsHandler(callsTwo{})
		return a
	}
	otherCompany := tenantClaims(company.Permissions)
	foreign := func(t *testing.T, key string, at time.Time, id, bind string) string {
		t.Helper()
		c, err := pagination.Encode(pagination.Cursor{Key: key, SortValue: at, ID: id, Bind: bind})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	type list struct {
		name, base, otherBase, sortKey, foreignBind, foreignID string
	}
	lists := []list{
		{"purchases", "/api/v1/marketplace/purchases?page_size=1&cursor=", "", "purchased_at:desc",
			query.WalletEntriesCursorBind(leadaccount.TenantID(company.TenantID)), "01a285f2-17a8-7b55-a0a4-415d907a57e1"},
		{"wallet entries", "/api/v1/lead-wallet/entries?page_size=1&cursor=", "", "at:desc",
			query.PurchasesCursorBind(platformlead.TenantID(company.TenantID), nil), purchaseA},
		{"contact calls", "/api/v1/platform/unverified-contacts/" + contactA + "/calls?page_size=1&cursor=", "/api/v1/platform/unverified-contacts/" + contactB + "/calls?page_size=1&cursor=", "logged_at:desc",
			query.PurchasesCursorBind(platformlead.TenantID(company.TenantID), nil), purchaseA},
	}
	for _, l := range lists {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			a := build(t)
			issuer, replayer := company, otherCompany
			if l.name == "contact calls" {
				issuer, replayer = staff, staff
			}
			first := strings.Replace(l.base, "&cursor=", "", 1)
			rec := doRequest(t, wireMux(t, issuer, a), "GET", first, nil)
			var page struct {
				NextCursor string `json:"next_cursor"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK || page.NextCursor == "" {
				t.Fatalf("first page: %d %s (%v)", rec.Code, rec.Body.String(), err)
			}
			cursor := url.QueryEscape(page.NextCursor)
			if rec := doRequest(t, wireMux(t, issuer, a), "GET", l.base+cursor, nil); rec.Code != http.StatusOK {
				t.Errorf("its own cursor: %d %s, want 200", rec.Code, rec.Body.String())
			}
			replay := l.base
			if l.otherBase != "" {
				replay = l.otherBase // the same staff reads another contact's calls
			}
			if rec := doRequest(t, wireMux(t, replayer, a), "GET", replay+cursor, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_cursor") {
				t.Errorf("another scope's cursor: %d %s, want 400 invalid_cursor", rec.Code, rec.Body.String())
			}
			other := url.QueryEscape(foreign(t, l.sortKey, browseNow, l.foreignID, l.foreignBind))
			if rec := doRequest(t, wireMux(t, issuer, a), "GET", l.base+other, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_cursor") {
				t.Errorf("another list's cursor: %d %s, want 400 invalid_cursor", rec.Code, rec.Body.String())
			}
		})
	}
}
