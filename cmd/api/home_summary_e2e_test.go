//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// End-to-end HTTP contract of GET /api/v1/home/summary (web contract A-1): the kind
// check, the route gate, the absence of a widget the caller may not see, the scope and
// the company name, over real Postgres and the real routes.
package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/ports"
)

func (f e2eFixture) homeSummary(t *testing.T, tok, kind string) (int, []byte) {
	t.Helper()
	r := f.doWithHeaders(t, http.MethodGet, "/api/v1/home/summary?kind="+kind, tok, nil, nil)
	return r.status, r.body
}

func TestE2E_HomeSummary_AnswersTheKindsWidgetsOfTheOwner_AndOnlyThose(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "homeown")
	seed := seedOrdersList(t, f, owner.AccessToken) // 3 quotations, one approved into an order

	st, body := f.homeSummary(t, owner.AccessToken, "owner")
	require.Equal(t, http.StatusOK, st, string(body))
	var got ports.SummaryDto
	require.NoError(t, json.Unmarshal(body, &got))
	require.Equal(t, "owner", got.Kind)
	require.Equal(t, "all", got.Scope, "the company owner sees the whole company")
	require.NotEmpty(t, got.CompanyName)
	require.NotNil(t, got.Widgets.OrdersMonth)
	require.EqualValues(t, 1, got.Widgets.OrdersMonth.Total)
	require.Equal(t, []query.StateCount{{State: "quotation_approved", Count: 1}}, got.Widgets.OrdersMonth.ByState)
	require.EqualValues(t, 1, got.Widgets.OrdersMonth.Open)
	require.Nil(t, got.Widgets.MyOrders, "the owner Home carries no rep widget")
	require.Nil(t, got.Widgets.InvoicesToRaise)

	// Absent means absent on the wire: not null, not an empty object.
	var raw struct {
		Widgets map[string]json.RawMessage `json:"widgets"`
	}
	require.NoError(t, json.Unmarshal(body, &raw))
	require.Contains(t, keys(raw.Widgets), "orders_month")
	for _, other := range []string{"my_orders", "invoices_to_raise", "collections", "payment_reminders", "follow_ups"} {
		require.NotContains(t, keys(raw.Widgets), other, "another Home's widget is absent on the wire")
	}

	// The rep Home names the customer of the newest order.
	st, body = f.homeSummary(t, owner.AccessToken, "rep")
	require.Equal(t, http.StatusOK, st, string(body))
	require.NoError(t, json.Unmarshal(body, &got))
	require.Len(t, got.Widgets.MyOrders.Items, 1)
	require.Equal(t, seed.orderID, got.Widgets.MyOrders.Items[0].ID)
	require.Equal(t, "Scope Lead", got.Widgets.MyOrders.Items[0].Name)

	// The accounts Home: an empty queue is an empty list, never null.
	st, body = f.homeSummary(t, owner.AccessToken, "accounts")
	require.Equal(t, http.StatusOK, st, string(body))
	require.Contains(t, string(body), `"invoices_to_raise":{"count":0,"items":[]}`)
}

func TestE2E_HomeSummary_RefusesWhatItShould(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "homerefuse")

	st, body := f.homeSummary(t, owner.AccessToken, "boss")
	require.Equal(t, http.StatusBadRequest, st)
	require.Equal(t, "invalid_kind", decodeError2(t, body))
	st, _ = f.homeSummary(t, owner.AccessToken, "")
	require.Equal(t, http.StatusBadRequest, st)

	st, _ = f.homeSummary(t, "", "owner")
	require.Equal(t, http.StatusUnauthorized, st)

	// The Home is everyone's landing page (web review RW1-I1): a member with no permission
	// any widget needs still gets a 200, with no widget in it (each stays absent per its own
	// gate), never a 403.
	_, memberTok := f.createMemberAndLogin(t, owner, "homeplain")
	for _, kind := range []string{"owner", "office", "rep", "accounts"} {
		st, body = f.homeSummary(t, memberTok, kind)
		require.Equal(t, http.StatusOK, st, string(body))
		var raw struct {
			Kind    string                     `json:"kind"`
			Widgets map[string]json.RawMessage `json:"widgets"`
		}
		require.NoError(t, json.Unmarshal(body, &raw))
		require.Equal(t, kind, raw.Kind)
		require.Empty(t, raw.Widgets, "%s: no widget the member may not see: %s", kind, body)
	}
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func decodeError2(t *testing.T, body []byte) string {
	t.Helper()
	return decodeError(t, body).Error
}
