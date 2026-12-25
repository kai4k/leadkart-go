package ports

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	tenancy "github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// Task 10: the cancel's money refusals on the wire. A field refusal is 422 validation_failed naming its field (a refund
// reference past its limit too); a refund reference another payment has is 409 payment_duplicate_reference; an invoice
// whose receivable has not opened is 409 receivable_opening; cheques still in hand for the order are 409
// order_has_cheques_in_hand listing them; a refund without the right to record payments is 403 permission_required.
func TestMapOrderMutation_CancelWithMoneyRefusals(t *testing.T) {
	t.Parallel()
	answer := func(err error) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/cancel", nil)
		mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req, fmt.Errorf("cancel: %w", err), "cancel order")
		return rec
	}
	var body struct {
		Error   string              `json:"error"`
		Errors  map[string][]string `json:"errors"`
		Cheques []ChequeInHandDto   `json:"cheques"`
	}
	for _, tc := range []struct {
		field, reason string
	}{{"money", "required"}, {"refund", "required"}, {"refund.method", "invalid"}, {"refund.refunded_on", "before_money"}} {
		rec := answer(&command.FieldError{Field: tc.field, Reason: tc.reason, Err: order.ErrInvalid})
		body.Errors = nil
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, "validation_failed", body.Error)
		require.Equal(t, map[string][]string{tc.field: {tc.reason}}, body.Errors)
	}

	cheque := order.ChequeRef{ID: "c1", Number: "000123", AmountPaise: 5_000, Status: "deposited"}
	rec := answer(&order.ChequesInHandError{Cheques: []order.ChequeRef{cheque}})
	require.Equal(t, http.StatusConflict, rec.Code)
	body.Cheques = nil
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "order_has_cheques_in_hand", body.Error)
	require.Equal(t, []ChequeInHandDto{{ID: "c1", Number: "000123", AmountPaise: 5_000, Status: "deposited"}}, body.Cheques)

	rec = answer(command.ErrRefundNotPermitted)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), `"permission_required"`)

	// a refund reference past the payments' limit is the field's refusal, not the generic text limit's code
	rec = answer(&command.FieldError{Field: "refund.reference", Reason: "too_long", Err: &textlimit.Error{Field: "reference", Max: 100, Unit: textlimit.UnitChars}})
	body.Errors = nil
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, map[string][]string{"refund.reference": {"too_long"}}, body.Errors)

	// ruling C2: a refund reference another payment has; M4: an invoice whose receivable has not opened
	for err, code := range map[error]string{payment.ErrAlreadyExistsForExternalReference: "payment_duplicate_reference", receivable.ErrOpening: "receivable_opening"} {
		rec = answer(err)
		require.Equal(t, http.StatusConflict, rec.Code, code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, code, body.Error)
	}
}

// emptyReader answers every receipts read with no receipts: the refusal under test is the name search's, before any read.
type emptyReader struct{}

// CountReceipts satisfies the reader; no test here counts.
func (emptyReader) CountReceipts(context.Context, tenancy.ID, query.ReceiptFilter, int) (int, error) {
	return 0, nil
}

func (emptyReader) ListReceiptsPage(context.Context, tenancy.ID, query.ReceiptFilter, listquery.Sort, pagination.Cursor, int) (query.ReceiptScan, error) {
	return query.ReceiptScan{}, nil
}

// manyCustomers is a directory whose name search matches more leads than a list may filter by.
type manyCustomers struct{ query.LeadDirectory }

func (manyCustomers) SearchByName(_ context.Context, _ tenancy.ID, _ string, limit int) ([]string, error) {
	ids := make([]string, limit)
	for i := range ids {
		ids[i] = "lead-" + strconv.Itoa(i)
	}
	return ids, nil
}

// A text that names too many customers is a 400, never a 500 and never a truncated list (a text that starts many receipt numbers is no
// refusal: the walk answers a short page with more to come).
func TestOrdersHTTP_ReceiptsListRefusesANameThatMatchesTooManyCustomers(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	p := wholeCompany()
	for name, c := range map[string]struct {
		reader query.ReceiptListReader
		dir    query.LeadDirectory
		code   string
	}{
		"customers": {emptyReader{}, manyCustomers{}, "customer_query_too_broad"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
				Queries: app.Queries{ListReceipts: query.NewListReceiptsPageHandler(c.reader, unusedLeadSource{}, query.WithCustomers(c.dir))}}
			rec := routedAs(t, a, tid, p, http.MethodGet, "/api/v1/orders/receipts?q=sh", "")
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			var got struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			require.Equal(t, c.code, got.Error)
		})
	}
}

type ReceiptsReaderForTest = query.ReceiptListReader

// twoReceipts answers two receipts whatever is asked (at most the read's limit): a page of one has a next page.
type twoReceipts struct{}

// CountReceipts satisfies the reader; no test here counts.
func (twoReceipts) CountReceipts(context.Context, tenancy.ID, query.ReceiptFilter, int) (int, error) {
	return 0, nil
}

func (twoReceipts) ListReceiptsPage(_ context.Context, _ tenancy.ID, _ query.ReceiptFilter, _ listquery.Sort, _ pagination.Cursor, limit int) (query.ReceiptScan, error) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	rows := []query.ReceiptRow{
		{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), ReceivedOn: at}, CreatedAt: at, PendingSince: at},
		{ReceiptRowView: query.ReceiptRowView{ID: uuid.NewString(), ReceivedOn: at.Add(-time.Hour)}, CreatedAt: at, PendingSince: at},
	}
	return query.ReceiptScan{Rows: rows[:min(limit, len(rows))]}, nil
}

// Re-review m1 and LF-SB-2: a receipts cursor is bound to the receipts list and the tenant it was issued for.
func TestOrdersHTTP_ReceiptsListRefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	mine := tenancy.ID(uuid.NewString())
	a := app.Application{Leads: unusedLeadSource{}, LeadTeam: noTeam{},
		Queries: app.Queries{ListReceipts: query.NewListReceiptsPageHandler(twoReceipts{}, unusedLeadSource{})}}
	get := func(cursor string) *httptest.ResponseRecorder {
		return routedAs(t, a, mine, wholeCompany(), http.MethodGet, "/api/v1/orders/receipts?page_size=1&cursor="+cursor, "")
	}
	bindtest.ForTenant(t, pagination.ListOrdersReceipts, mine,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "date:desc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}

func TestWriteTargetsError_Problems(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err    error
		status int
		want   map[string]any
	}{
		{&command.VersionConflictError{MembershipID: "m", Period: "2026-11", CurrentVersion: 2}, 409, map[string]any{"error": "target_version_conflict", "membership_id": "m", "period": "2026-11", "current_version": 2.0}},
		{&command.MemberNotFoundError{MembershipID: "m"}, 404, map[string]any{"error": "member_not_found", "membership_id": "m"}},
		{&command.NotEligibleError{MembershipID: "m"}, 422, map[string]any{"error": "member_not_eligible", "membership_id": "m"}},
		{&command.ProductInactiveError{ProductID: "p"}, 422, map[string]any{"error": "product_inactive", "product_id": "p"}},
		{command.ErrSelfTarget, 403, map[string]any{"error": "self_modification_forbidden"}},
		{command.ErrPeriodLocked, 422, map[string]any{"error": "period_locked"}},
		{command.ErrReasonNeeded, 422, map[string]any{"error": "reason_required"}},
		{command.ErrTooManyPlans, 422, map[string]any{"error": "too_many_plans"}},
		{command.ErrTooManyPeriods, 422, map[string]any{"error": "too_many_periods"}},
		{targetplan.ErrInvalidPeriod, 400, map[string]any{"error": "invalid_period"}},
		{targetplan.ErrInvalidPlan, 422, map[string]any{"error": "invalid_target_plan"}},
	} {
		rec := httptest.NewRecorder()
		writeTargetsError(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/", nil), c.err)
		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, c.status, rec.Code, c.err)
		for k, v := range c.want {
			require.Equal(t, v, body[k], "%v: %s", c.err, k)
		}
	}
}

func TestOrdersHTTP_TargetRoutesAndBadRequests(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Orders
	tid := uuid.NewString()
	call := func(perms []string, method, path string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		AddTargetRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), app.Application{}, claimsVerifier{&jwt.Claims{
			RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()}, SecurityStamp: "s", FamilyID: uuid.NewString(),
			MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme", Permissions: perms,
		}}, freshStamps{})
		r := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		r.Header.Set("Authorization", "Bearer x")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	rep := []string{p.Orders.Read}
	require.Equal(t, http.StatusForbidden, call(rep, http.MethodPut, "/api/v1/sales-targets").Code)
	require.Equal(t, http.StatusForbidden, call(rep, http.MethodPut, "/api/v1/sales-targets/2026-11").Code)
	require.Equal(t, http.StatusForbidden, call([]string{p.Targets.Manage}, http.MethodGet, "/api/v1/sales-targets").Code)
	require.Contains(t, call(rep, http.MethodGet, "/api/v1/sales-targets?from=2026-11").Body.String(), "invalid_period")
	require.Contains(t, call(rep, http.MethodGet, "/api/v1/sales-targets/nope/2026-11/history").Body.String(), "invalid_membership_id")
}

type oneReport struct{ child string }

func (o oneReport) Subtree(_ context.Context, _ tenancy.ID, m string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: m}, {ID: o.child, Depth: 1}}, nil
}

func TestTargetReach_ReadAllWidensNothingAndAdminReachesTheCompany(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	child := uuid.NewString()
	reach := func(perms ...string) leadscope.Reach {
		ctx := authn.WithClaims(t.Context(), &jwt.Claims{MembershipID: uuid.NewString(), TenantID: uuid.NewString(), Permissions: perms})
		r, err := TargetReach(ctx, oneReport{child: child})
		require.NoError(t, err)
		return r
	}
	team := reach(p.Orders.Orders.ReadAll, p.Orders.Targets.Manage)
	require.False(t, team.Company())
	require.Equal(t, []string{child}, team.Team())
	require.True(t, reach(p.Meta.TenantAdmin).Company())
}
