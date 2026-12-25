// The Home's component test (ADR 0062): the real application behind the real routes and auth gates,
// with every neighbour module faked. What each neighbour's SQL answers is proven in that module's
// adapters; which widgets a caller sees is proven in app/query.
package service_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
	"github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/home/service"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

const (
	company   = "0190a000-0000-7000-8000-00000000c0de"
	ownerID   = "0190a000-0000-7000-8000-0000000000aa"
	repID     = "0190a000-0000-7000-8000-0000000000bb"
	repsLead  = "0190a000-0000-7000-8000-00000000ead1"
	orderedID = "0190a000-0000-7000-8000-0000000000d1"
)

// neighbours answers every query interface of the Home with one small company: one approved
// quotation on the rep's lead. It records the scope each scoped read was given.
type neighbours struct{ dispatchRead []homefacts.LeadRestriction }

func (*neighbours) Policy(context.Context, tenancy.ID) (homefacts.BusinessPolicy, error) {
	return homefacts.BusinessPolicy{}, nil
}

func (*neighbours) StateCounts(context.Context, tenancy.ID, homefacts.LeadRestriction, time.Time, time.Time) ([]homefacts.StateCount, error) {
	return []homefacts.StateCount{{State: "quotation_approved", Count: 1}}, nil
}

//nolint:nilnil // test double: nothing is waiting here
func (*neighbours) Queues(context.Context, tenancy.ID, homefacts.LeadRestriction, time.Time, []string, int) (map[string]homefacts.WaitingOrders, error) {
	return nil, nil
}

func (*neighbours) Recent(context.Context, tenancy.ID, homefacts.LeadRestriction, int) ([]homefacts.OrderRow, error) {
	return []homefacts.OrderRow{{ID: orderedID, CustomerLeadID: repsLead}}, nil
}

func (*neighbours) Receivables(context.Context, tenancy.ID, homefacts.LeadRestriction, time.Time, int) (homefacts.Receivables, error) {
	return homefacts.Receivables{}, nil
}

func (*neighbours) Cheques(context.Context, tenancy.ID, homefacts.LeadRestriction, time.Time) (homefacts.Cheques, error) {
	return homefacts.Cheques{}, nil
}

func (*neighbours) CollectedByDay(context.Context, tenancy.ID, homefacts.LeadRestriction, time.Time, time.Time, int) ([]homefacts.DayAmount, error) {
	return nil, nil
}

func (*neighbours) RecentPayments(context.Context, tenancy.ID, homefacts.LeadRestriction, int, int) ([]homefacts.PaymentRow, error) {
	return nil, nil
}

func (*neighbours) TopProducts(context.Context, tenancy.ID, homefacts.LeadRestriction, string, time.Time, time.Time, int) ([]homefacts.ProductSale, error) {
	return nil, nil
}

//nolint:nilnil // test double: nothing is waiting here
func (*neighbours) Customers(context.Context, tenancy.ID, homefacts.LeadRestriction, []string) (map[string]homefacts.OrderRow, error) {
	return nil, nil
}

func (*neighbours) SalesBySeller(context.Context, tenancy.ID, homefacts.LeadRestriction, string, time.Time, time.Time, int) ([]homefacts.SellerSale, error) {
	return nil, nil
}

//nolint:nilnil // test double: nothing is waiting here
func (*neighbours) Goals(context.Context, tenancy.ID, string, homefacts.MemberRestriction) (map[string]int64, error) {
	return nil, nil
}

//nolint:nilnil // test double: nothing is waiting here
func (*neighbours) MemberSales(context.Context, tenancy.ID, homefacts.MemberRestriction, string, time.Time, time.Time) (map[string]int64, error) {
	return nil, nil
}

func (*neighbours) SalesByDay(context.Context, tenancy.ID, homefacts.LeadRestriction, string, time.Time, time.Time) ([]homefacts.DayIndexAmount, error) {
	return nil, nil
}

func (*neighbours) Contacts(context.Context, tenancy.ID, []string) (map[string]leadcontact.Contact, error) {
	return map[string]leadcontact.Contact{repsLead: {Name: "Scope Lead"}}, nil
}

func (*neighbours) Name(context.Context, tenancy.ID) (string, error) { return "Acme Pharma", nil }

func (*neighbours) LeadIDsAssignedTo(context.Context, tenancy.ID, []string) ([]string, error) {
	return []string{repsLead}, nil
}

func (*neighbours) AssigneeOf(context.Context, tenancy.ID, string) (string, bool, error) {
	return repID, true, nil
}

func (n *neighbours) State(_ context.Context, _ tenancy.ID, r homefacts.LeadRestriction, _, _ time.Time, _, _ int) (homefacts.DispatchState, error) {
	n.dispatchRead = append(n.dispatchRead, r)
	return homefacts.DispatchState{}, nil
}

func (*neighbours) StockAlerts(context.Context, tenancy.ID, time.Time, int) (homefacts.StockAlerts, error) {
	return homefacts.StockAlerts{}, nil
}

//nolint:nilnil // test double: nothing is waiting here
func (*neighbours) ProductNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return nil, nil
}

func (*neighbours) Agenda(context.Context, tenancy.ID, string, time.Time, time.Time, time.Time, int) (homefacts.Agenda, error) {
	return homefacts.Agenda{}, nil
}

//nolint:nilnil // test double: nothing is waiting here
func (*neighbours) MemberNames(context.Context, tenancy.ID, []string) (map[string]homefacts.MemberName, error) {
	return nil, nil
}

func (*neighbours) ActiveMembers(context.Context, tenancy.ID) (int64, error) { return 1, nil }

func (*neighbours) ToSet(context.Context, tenancy.ID, leadscope.Reach, string) (int64, error) {
	return 0, nil
}

func (*neighbours) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return nil, nil
}

func (*neighbours) ToFix(context.Context, tenancy.ID) (map[string]int64, error) {
	return map[string]int64{"products": 12}, nil
}

func (*neighbours) CompanyGaps(context.Context, tenancy.ID) ([]completeness.Gap, error) {
	return []completeness.Gap{completeness.GapOf(completeness.KindCompany, "state")}, nil
}

// gaps is one module's completeness counter; it answers only for the company it is asked about.
type gaps []completeness.Kind

func (g gaps) Counts(_ context.Context, tenantID tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	var totals []completeness.Total
	for _, k := range g {
		if tenantID == company {
			totals = append(totals, completeness.Total{Kind: k, Records: 1})
		}
	}
	return totals, nil, nil
}

type noPermissionRequests struct{}

func (noPermissionRequests) OldestDecidable(context.Context, tenancy.ID, int) (query.PermissionRequests, error) {
	return query.PermissionRequests{}, nil
}

type noOrderApprovals struct{}

func (noOrderApprovals) OldestDecidable(context.Context, tenancy.ID, query.Caller, int, int) (query.OrderApprovals, error) {
	return query.OrderApprovals{}, nil
}

type noEmailChanges struct{}

func (noEmailChanges) Decidable(context.Context, tenancy.ID, int) (query.EmailChangeRequests, error) {
	return query.EmailChangeRequests{}, nil
}

type tokens map[string]*jwt.Claims

func (v tokens) Verify(token string) (*jwt.Claims, error) {
	if c, ok := v[token]; ok {
		return c, nil
	}
	return nil, jwt.ErrInvalidToken
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

func claimsOf(membershipID string, perms ...string) *jwt.Claims {
	c := &jwt.Claims{
		TenantID: company, TenantSlug: "acme", MembershipID: membershipID,
		SecurityStamp: "stamp", FamilyID: "0190a000-0000-7000-8000-0000000000f1", Permissions: perms,
	}
	c.Subject = "0190a000-0000-7000-8000-0000000000ff"
	return c
}

// serve builds the module's application over the fakes and serves its routes as the host does.
func serve(t *testing.T) (*neighbours, func(token, path string, headers ...string) (int, []byte)) {
	t.Helper()
	p := permission.IdentityPermissions
	operator := claimsOf("0190a000-0000-7000-8000-0000000000cc", p.Platform.TenantsView)
	operator.TenantID, operator.TenantSlug, operator.IsPlatform = "0190a000-0000-7000-8000-000000000001", authn.PlatformTenantSlug, true
	verifier := tokens{
		"owner":    claimsOf(ownerID, p.Meta.TenantAdmin),
		"rep":      claimsOf(repID, p.Orders.Orders.Read, p.Dispatch.ConsignmentNotes.Read),
		"plain":    claimsOf(repID),
		"operator": operator,
	}
	n := &neighbours{}
	application := service.NewApplication(service.Neighbours{
		Orders: n, Leads: n, Companies: n, Assigned: n, Dispatch: n, Inventory: n, Reminders: n, Identity: n, Targets: n, Team: n, People: n, Tasks: n, Layouts: n, Board: n, Performance: n,
		PermissionRequests: noPermissionRequests{}, OrderApprovals: noOrderApprovals{}, EmailChanges: noEmailChanges{},
		ProductGaps:           gaps{completeness.KindProduct, completeness.KindBatch},
		SupplierGaps:          gaps{completeness.KindSupplier},
		CustomerGaps:          gaps{completeness.KindCustomer},
		OpeningReceivableGaps: gaps{completeness.KindOpeningReceivable},
		OpeningPayableGaps:    gaps{completeness.KindOpeningPayable},
		ToFix:                 n, CompanyGaps: n,
		Now: func() time.Time { return time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC) },
	})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	ports.AddRoutes(mux, log, application.Summary, application.Team, application.Approvals, nil, nil, verifier, freshStamps{})
	ports.AddCompletenessRoutes(mux, log, application.Completeness, verifier, freshStamps{})
	active := func(context.Context, string) (authn.TenantScopeState, error) { return authn.TenantScopeActive, nil }
	srv := httptest.NewServer(authn.TenantScope(active, log)(mux))
	t.Cleanup(srv.Close)
	return n, func(token, path string, headers ...string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, http.NoBody)
		require.NoError(t, err)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, body
	}
}

// summaryBody is the summary with each widget left raw: absent on the wire means no key at all.
type summaryBody struct {
	Kind        string                     `json:"kind"`
	Scope       string                     `json:"scope"`
	CompanyName string                     `json:"company_name"`
	Widgets     map[string]json.RawMessage `json:"widgets"`
}

func decode[T any](t *testing.T, status int, body []byte) T {
	t.Helper()
	require.Equal(t, http.StatusOK, status, string(body))
	var out T
	require.NoError(t, json.Unmarshal(body, &out))
	return out
}

func TestComponent_HomeSummary_OwnerGetsEachKindsWidgetsAndOnlyThose(t *testing.T) {
	t.Parallel()
	_, get := serve(t)

	status, body := get("owner", "/api/v1/home/summary?kind=owner")
	got := decode[summaryBody](t, status, body)
	require.Equal(t, "owner", got.Kind)
	require.Equal(t, "all", got.Scope)
	require.Equal(t, "Acme Pharma", got.CompanyName)
	require.Contains(t, got.Widgets, "orders_month")
	for _, other := range []string{"my_orders", "invoices_to_raise", "collections", "payment_reminders", "follow_ups"} {
		require.NotContains(t, got.Widgets, other, "another Home's widget is absent on the wire")
	}

	status, body = get("owner", "/api/v1/home/summary?kind=rep")
	require.Contains(t, string(decode[summaryBody](t, status, body).Widgets["my_orders"]), "Scope Lead", "the newest order names its customer")

	status, body = get("owner", "/api/v1/home/summary?kind=accounts")
	require.JSONEq(t, `{"count":0,"items":[]}`, string(decode[summaryBody](t, status, body).Widgets["invoices_to_raise"]),
		"an empty queue is an empty list, never null")
}

func TestComponent_HomeSummary_ReadsInsideTheCallersLeadScope(t *testing.T) {
	t.Parallel()
	n, get := serve(t)

	status, body := get("rep", "/api/v1/home/summary?kind=office")
	require.Equal(t, "own", decode[summaryBody](t, status, body).Scope)
	require.Equal(t, []homefacts.LeadRestriction{{Restricted: true, LeadIDs: []string{repsLead}}}, n.dispatchRead)

	n.dispatchRead = nil
	status, body = get("owner", "/api/v1/home/summary?kind=office")
	require.Equal(t, "all", decode[summaryBody](t, status, body).Scope)
	require.Equal(t, []homefacts.LeadRestriction{{}}, n.dispatchRead)
}

func TestComponent_HomeSummary_RefusesWhatItShould(t *testing.T) {
	t.Parallel()
	_, get := serve(t)

	for _, kind := range []string{"boss", ""} {
		status, body := get("owner", "/api/v1/home/summary?kind="+kind)
		require.Equal(t, http.StatusBadRequest, status)
		require.Contains(t, string(body), `"invalid_kind"`)
	}
	status, _ := get("", "/api/v1/home/summary?kind=owner")
	require.Equal(t, http.StatusUnauthorized, status)

	// The Home is everyone's landing page (web review RW1-I1): no permission means no widget, never a 403.
	for _, kind := range []string{"owner", "office", "rep", "accounts"} {
		status, body := get("plain", "/api/v1/home/summary?kind="+kind)
		// Own figures need no permission; nothing else is there.
		for key := range decode[summaryBody](t, status, body).Widgets {
			require.Contains(t, []string{"workday", "today", "my_orders", "follow_ups", "next_visit", "target", "pipeline", "leaderboard"}, key, "%s: %s", kind, body)
		}
	}
}

func TestComponent_DataCompleteness_AnswersEveryModulesCountsInOrder_ForStaffInsideTheScope(t *testing.T) {
	t.Parallel()
	_, get := serve(t)

	status, body := get("owner", "/api/v1/data-completeness")
	got := decode[ports.DataCompletenessDto](t, status, body)
	kinds := make([]completeness.Kind, 0, len(got.Kinds))
	for _, k := range got.Kinds {
		kinds = append(kinds, k.Kind)
	}
	require.Equal(t, []completeness.Kind{
		completeness.KindProduct, completeness.KindBatch, completeness.KindSupplier, completeness.KindCustomer,
		completeness.KindOpeningReceivable, completeness.KindOpeningPayable,
	}, kinds)
	require.Len(t, got.ToFix, 1)
	require.Len(t, got.Company.Missing, 1)

	status, body = get("operator", "/api/v1/data-completeness",
		authn.TenantScopeHeader, company, authn.TenantScopeReasonHeader, "support call")
	require.Equal(t, got, decode[ports.DataCompletenessDto](t, status, body), "staff read the company's, inside its scope")

	status, _ = get("rep", "/api/v1/data-completeness")
	require.Equal(t, http.StatusForbidden, status)
}

func (*neighbours) Workday(context.Context, tenancy.ID, string) (homefacts.Workday, error) {
	return homefacts.Workday{State: "not_started", ReportMode: "optional"}, nil
}

func (*neighbours) PendingDecisions(context.Context, tenancy.ID) (homefacts.PeopleDecisions, error) {
	return homefacts.PeopleDecisions{}, nil
}

func (*neighbours) ToReview(context.Context, tenancy.ID, string) (int64, error) { return 0, nil }

func (*neighbours) GetByKeys(_ context.Context, tenantID tenancy.ID, member, kind string) (*memberlayout.MemberLayout, error) {
	return memberlayout.UnmarshalMemberLayoutFromDB(tenantID, member, kind, memberlayout.Layout{Reset: true}, 0, time.Time{}), nil
}

func (*neighbours) TeamOverdue(context.Context, tenancy.ID, homefacts.OwnerScope, time.Time, int) (homefacts.AssigneeCounts, error) {
	return homefacts.AssigneeCounts{}, nil
}

func (*neighbours) LeadPool(context.Context, tenancy.ID, time.Time) (homefacts.LeadPool, error) {
	return homefacts.LeadPool{}, nil
}

func (*neighbours) HotNotCalled(context.Context, tenancy.ID, homefacts.OwnerScope, time.Time, int) (homefacts.HotLeads, error) {
	return homefacts.HotLeads{}, nil
}

func (*neighbours) LeadLoad(context.Context, tenancy.ID, homefacts.OwnerScope, int) (homefacts.AssigneeCounts, error) {
	return homefacts.AssigneeCounts{}, nil
}

func (*neighbours) Pipeline(context.Context, tenancy.ID, homefacts.OwnerScope, time.Time, time.Time) (homefacts.Pipeline, error) {
	return homefacts.Pipeline{}, nil
}

func (*neighbours) Leaderboard(context.Context, tenancy.ID, string, time.Time, time.Time, bool) (homefacts.Leaderboard, error) {
	return homefacts.Leaderboard{}, nil
}

func (*neighbours) TeamCalls(context.Context, tenancy.ID, string, leadscope.Scope, time.Time) ([]homefacts.MemberCalls, error) {
	return nil, nil
}

func (*neighbours) UpdateByID(context.Context, tenancy.ID, string, string, func(*memberlayout.MemberLayout) error) error {
	return nil
}
