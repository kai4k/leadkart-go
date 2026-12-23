//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end HTTP contract of the Orders and Quotations LISTS (G1a):
// GET /api/v1/orders/orders and GET /api/v1/orders/quotations. Same keyset
// envelope as GET /users (items / has_more / next_cursor), filters, ProblemDetails
// errors, the single-item permission, tenant scoping and the operator header scope.

package ports_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestHTTP_OrdersList_Quotations(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "qlist")
	tok := owner.AccessToken
	seed := hosttest.SeedOrdersList(t, f, tok)

	st, page, body := hosttest.ListQuotations(t, f, tok, "", nil)
	if st != http.StatusOK || len(page.Items) != 3 || page.HasMore {
		t.Fatalf("list: %d %s", st, body)
	}
	if page.Items[0].ID != seed.QuoteIDs[2] || page.Items[2].ID != seed.QuoteIDs[0] {
		t.Fatalf("not newest first: %+v", page.Items)
	}
	if page.Items[0].State != "approved" || len(page.Items[0].Items) != 1 {
		t.Fatalf("item shape: %+v", page.Items[0])
	}

	// Paging by cursor walks every row exactly once.
	_, p1, _ := hosttest.ListQuotations(t, f, tok, "?page_size=2", nil)
	if len(p1.Items) != 2 || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("page 1: %+v", p1)
	}
	_, p2, _ := hosttest.ListQuotations(t, f, tok, "?page_size=2&cursor="+url.QueryEscape(p1.NextCursor), nil)
	if len(p2.Items) != 1 || p2.HasMore || p2.Items[0].ID != seed.QuoteIDs[0] {
		t.Fatalf("page 2: %+v", p2)
	}

	// Filters.
	if _, got, _ := hosttest.ListQuotations(t, f, tok, "?status=draft", nil); len(got.Items) != 2 {
		t.Fatalf("status=draft: %d items", len(got.Items))
	}
	if _, got, _ := hosttest.ListQuotations(t, f, tok, "?customer_lead_id="+seed.Lead, nil); len(got.Items) != 1 || got.Items[0].ID != seed.QuoteIDs[0] {
		t.Fatalf("customer filter: %+v", got.Items)
	}
	// The days are the company's business days (+05:30 by default, RW2-3), not UTC days.
	businessToday := expiry.BusinessDay(time.Now(), commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)
	future := businessToday.AddDate(0, 0, 2).Format("2006-01-02")
	if _, got, _ := hosttest.ListQuotations(t, f, tok, "?placed_from="+future, nil); len(got.Items) != 0 || got.Items == nil {
		t.Fatalf("future placed_from should be an empty non-null list: %+v", got)
	}
	today := businessToday.Format("2006-01-02")
	if _, got, _ := hosttest.ListQuotations(t, f, tok, "?placed_from="+today+"&placed_to="+today, nil); len(got.Items) != 3 {
		t.Fatalf("placed_to is inclusive of its day: %d items", len(got.Items))
	}

	// Bad input -> 400 ProblemDetails with a code.
	for qs, code := range map[string]string{
		"?status=bogus":                                "invalid_status_filter",
		"?customer_lead_id=nope":                       "invalid_customer_lead_id",
		"?placed_from=yesterday":                       "invalid_placed_from",
		"?placed_to=2026-13-40":                        "invalid_placed_to",
		"?cursor=%21%21":                               "invalid_cursor",
		"?page_size=abc":                               "invalid_page_size",
		"?placed_from=2026-11-05&placed_to=2026-11-01": "invalid_placed_range",
	} {
		st, _, body := hosttest.ListQuotations(t, f, tok, qs, nil)
		if st != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", qs, st, body)
			continue
		}
		var e struct{ Error string }
		if err := json.Unmarshal(body, &e); err != nil {
			t.Fatalf("decode error body: %v", err)
		}
		if e.Error != code {
			t.Errorf("%s: error code %q, want %q", qs, e.Error, code)
		}
	}
}

func TestHTTP_OrdersList_Orders(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "olist")
	tok := owner.AccessToken
	seed := hosttest.SeedOrdersList(t, f, tok)

	st, page, body := hosttest.ListOrders(t, f, tok, "", nil)
	if st != http.StatusOK || len(page.Items) != 1 || page.Items[0].ID != seed.OrderID {
		t.Fatalf("list: %d %s", st, body)
	}
	if page.Items[0].State != "quotation_approved" || page.Items[0].GrandTotalPaise != 106200 || page.Items[0].TenantID != owner.TenantID {
		t.Fatalf("order dto: %+v", page.Items[0])
	}
	if _, got, _ := hosttest.ListOrders(t, f, tok, "?status=cancelled", nil); len(got.Items) != 0 || got.Items == nil {
		t.Fatalf("status=cancelled: %+v", got)
	}
	if _, got, _ := hosttest.ListOrders(t, f, tok, "?status=quotation_approved", nil); len(got.Items) != 1 {
		t.Fatalf("status=quotation_approved: %+v", got)
	}
	if st, _, body := hosttest.ListOrders(t, f, tok, "?status=bogus", nil); st != http.StatusBadRequest {
		t.Fatalf("status=bogus: %d %s", st, body)
	}
	if st, _, body := hosttest.ListOrders(t, f, tok, "?customer_lead_id=nope", nil); st != http.StatusBadRequest {
		t.Fatalf("bad lead: %d %s", st, body)
	}
	if st, _, body := hosttest.ListOrders(t, f, tok, "?cursor=%21%21", nil); st != http.StatusBadRequest {
		t.Fatalf("bad cursor: %d %s", st, body)
	}
	// a cursor that decodes but names no UUID is as invalid as one that does not decode (it was a 500)
	notUUID := func(list string) string {
		token, err := pagination.Encode(pagination.Cursor{SortValue: time.Now().UTC(), ID: "not-a-uuid"}, pagination.BindTenant(list, owner.TenantID))
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		return url.QueryEscape(token)
	}
	for path, list := range map[string]func() int{
		"orders": func() int {
			st, _, _ := hosttest.ListOrders(t, f, tok, "?cursor="+notUUID(pagination.ListOrdersOrders), nil)
			return st
		},
		"quotations": func() int {
			st, _, _ := hosttest.ListQuotations(t, f, tok, "?cursor="+notUUID(pagination.ListOrdersQuotations), nil)
			return st
		},
	} {
		if st := list(); st != http.StatusBadRequest {
			t.Fatalf("%s: a cursor whose id is not a UUID answers %d, want 400", path, st)
		}
	}
}

func TestHTTP_OrdersList_TenantScopeAndPermissions(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "scopea")
	b := f.RegisterAndLogin(t, "scopeb")
	seedA := hosttest.SeedOrdersList(t, f, a.AccessToken)

	// Tenant B sees none of A's rows.
	if _, got, body := hosttest.ListOrders(t, f, b.AccessToken, "", nil); len(got.Items) != 0 {
		t.Fatalf("B sees A's orders: %s", body)
	}
	if _, got, body := hosttest.ListQuotations(t, f, b.AccessToken, "", nil); len(got.Items) != 0 {
		t.Fatalf("B sees A's quotations: %s", body)
	}
	// Naming A's customer in B's filter still finds nothing.
	if _, got, _ := hosttest.ListQuotations(t, f, b.AccessToken, "?customer_lead_id="+seedA.Lead, nil); len(got.Items) != 0 {
		t.Fatalf("B filter by A's lead leaked: %+v", got)
	}
	// B's browser-supplied X-Tenant-Id naming A grants nothing: for a tenant member the header is
	// IGNORED (openapi: "The header is IGNORED ... for every other caller"), so the list is answered
	// from B's own tenant, which holds no order.
	if st, got, body := hosttest.ListOrders(t, f, b.AccessToken, "", map[string]string{"X-Tenant-Id": a.TenantID}); st != http.StatusOK || len(got.Items) != 0 {
		t.Fatalf("X-Tenant-Id from a tenant member: %d %s, want 200 from the member's own tenant with no item", st, body)
	}

	// A member without a role holds neither orders.orders.read nor orders.quotations.read.
	_, memberTok := f.CreateMemberAndLogin(t, a, "nolist")
	if st, _, body := hosttest.ListOrders(t, f, memberTok, "", nil); st != http.StatusForbidden {
		t.Fatalf("member list orders: %d %s, want 403", st, body)
	}
	if st, _, body := hosttest.ListQuotations(t, f, memberTok, "", nil); st != http.StatusForbidden {
		t.Fatalf("member list quotations: %d %s, want 403", st, body)
	}

	// Anonymous -> 401.
	if st, _, _ := hosttest.ListOrders(t, f, "", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("anon orders: %d", st)
	}
	if st, _, _ := hosttest.ListQuotations(t, f, "", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("anon quotations: %d", st)
	}

	// An operator acting in A through X-Tenant-Id (read side) sees A's rows.
	op := f.MintPlatformTokenWith(t, nil, true)
	hdr := map[string]string{"X-Tenant-Id": a.TenantID}
	if st, got, body := hosttest.ListOrders(t, f, op, "", hdr); st != http.StatusOK || len(got.Items) != 1 {
		t.Fatalf("operator orders in A: %d %s", st, body)
	}
	if st, got, body := hosttest.ListQuotations(t, f, op, "", hdr); st != http.StatusOK || len(got.Items) != 3 {
		t.Fatalf("operator quotations in A: %d %s", st, body)
	}
}
