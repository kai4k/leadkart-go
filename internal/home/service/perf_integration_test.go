//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Latency of GET /api/v1/home/summary on a realistic company (web contract A-1, owner's
// requirement: no inefficient code, p95 under 150 ms). The dataset is seeded in bulk with SQL
// under the company's tenant (RLS applies): 20,000 orders over a year of which about 3% are
// open, 19,000 invoices with their payments and the receivables projection (about 15% still
// owed), 5,000 consignment notes (a few dozen open), 2,000 customers, 300 products with 1,500
// batches, 3,000 reminders of the owner (about 150 pending). Every Home kind is read many
// times over real HTTP, real auth and the real routes, sequentially, after a warm-up, by the
// owner (the whole company) and by a rep (the own scope over 80 customers, review RG1-I3).
// The 150 ms target is logged; the test fails only at five times it (review RG1-M10).

package service_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// perfBudget is the owner's target for the Home's p95 (logged); perfCeiling, five times it, is
// what fails the test (review RG1-M10: the measured p95 is about 20 ms, so only an order-of-
// magnitude regression crosses it, never a busy shared runner).
const (
	perfBudget  = 150 * time.Millisecond
	perfCeiling = 5 * perfBudget
)

// The Home runs on the real clock here, so the data is seeded relative to now(): the newest
// order was placed a moment ago and the year of orders before it is spaced 21 minutes apart,
// so the current month holds between about 70 (the 1st) and 2,000 (the last day) orders.
func perfNow() time.Time { return time.Now().UTC() }

func seedPerfCompany(t *testing.T, f hosttest.HTTPFixture, tenantID, membershipID string) {
	t.Helper()
	err := hosttest.TenantDo(t, f.Pool, tenantID, func(ctx context.Context, q *stddb.Queries) error {
		for i, step := range []func() error{
			func() error { return q.SeedPerfLeads(ctx, tenantID) },
			func() error { return q.SeedPerfProducts(ctx, tenantID) },
			func() error { return q.SeedPerfBatches(ctx, tenantID) },
			func() error {
				return q.SeedPerfOrders(ctx, stddb.SeedPerfOrdersParams{TenantID: tenantID, MembershipID: membershipID})
			},
			func() error {
				return q.SeedPerfInvoices(ctx, stddb.SeedPerfInvoicesParams{TenantID: tenantID, MembershipID: membershipID})
			},
			func() error {
				return q.SeedPerfSalesLedger(ctx, stddb.SeedPerfSalesLedgerParams{TenantID: tenantID, MembershipID: membershipID})
			},
			func() error {
				return q.SeedPerfCheques(ctx, stddb.SeedPerfChequesParams{TenantID: tenantID, MembershipID: membershipID})
			},
			func() error {
				return q.SeedPerfPayments(ctx, stddb.SeedPerfPaymentsParams{TenantID: tenantID, MembershipID: membershipID})
			},
			func() error { return q.SeedPerfReceivables(ctx, tenantID) },
			func() error {
				return q.SeedPerfConsignmentNotes(ctx, stddb.SeedPerfConsignmentNotesParams{TenantID: tenantID, MembershipID: membershipID})
			},
			func() error {
				return q.SeedPerfReminders(ctx, stddb.SeedPerfRemindersParams{TenantID: tenantID, MembershipID: membershipID})
			},
		} {
			if err := step(); err != nil {
				t.Fatalf("seed step %d: %v", i+1, err)
			}
		}
		return nil
	})
	require.NoError(t, err)
	hosttest.OwnerExec(t, f.Pool, func(ctx context.Context, q *stddb.Queries) error { return q.AnalyzeDatabase(ctx) })
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	return sorted[min(len(sorted)-1, int(float64(len(sorted))*p))]
}

// logFactTimings times each fact of the Home alone (the median of 15 runs), so a slow Home can
// be traced to the read that makes it slow.
func logFactTimings(t *testing.T, f hosttest.HTTPFixture, tenantID, membershipID string) {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	orders, dispatch, inventory := ordersadapters.NewHomeFacts(f.Pool, tx), dispatchadapters.NewHomeFacts(f.Pool, tx), inventoryadapters.NewHomeFacts(f.Pool, tx)
	crm, identity := crmadapters.NewHomeFacts(f.Pool, tx), identityadapters.NewHomeFacts(f.Pool, tx)
	tid := tenancy.ID(tenantID)
	now := perfNow()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := month.AddDate(0, 1, 0)
	all := homefacts.LeadRestriction{}
	probes := map[string]func() error{
		"orders.StateCounts(month)": func() error { _, err := orders.StateCounts(t.Context(), tid, all, month, nextMonth); return err },
		"orders.Queues(3 states)": func() error {
			_, err := orders.Queues(t.Context(), tid, all, now.AddDate(0, 0, -1), []string{"confirmed", "packed", "invoiced"}, 4)
			return err
		},
		"orders.Receivables(3 rows)": func() error { _, err := orders.Receivables(t.Context(), tid, all, now, 3); return err },
		"orders.CollectedByDay(week)": func() error {
			_, err := orders.CollectedByDay(t.Context(), tid, all, now.AddDate(0, 0, -7), now, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)
			return err
		},
		"orders.TopProducts(month)": func() error {
			_, err := orders.TopProducts(t.Context(), tid, all, commercepolicy.TargetsBilled, month, nextMonth, 5)
			return err
		},
		"orders.SalesBySeller(month)": func() error {
			_, err := orders.SalesBySeller(t.Context(), tid, all, commercepolicy.TargetsBilled, month, nextMonth, 5)
			return err
		},
		"orders.RecentPayments": func() error {
			_, err := orders.RecentPayments(t.Context(), tid, all, 6, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)
			return err
		},
		"dispatch.State": func() error {
			_, err := dispatch.State(t.Context(), tid, all, now, now.AddDate(0, 0, -1), 8, 3)
			return err
		},
		"inventory.StockAlerts": func() error { _, err := inventory.StockAlerts(t.Context(), tid, now, 3); return err },
		"crm.Agenda": func() error {
			_, err := crm.Agenda(t.Context(), tid, membershipID, now, now.Add(12*time.Hour), now.AddDate(0, 0, -1), 3)
			return err
		},
		"identity.ActiveMembers": func() error { _, err := identity.ActiveMembers(t.Context(), tid); return err },
	}
	names := make([]string, 0, len(probes))
	for name := range probes {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		var runs []time.Duration
		for range 15 {
			start := time.Now()
			require.NoError(t, probes[name](), name)
			runs = append(runs, time.Since(start))
		}
		slices.Sort(runs)
		t.Logf("FACT %-30s median=%v max=%v", name, runs[len(runs)/2], runs[len(runs)-1])
	}
}

// logNaiveReceivables times what the Home would cost WITHOUT the receivables projection: owed
// per invoice from the invoices, the payments and the credit notes of the whole company, the
// way a read of the source tables must. It is the measurement behind the projection.
func logNaiveReceivables(t *testing.T, f hosttest.HTTPFixture, tenantID string) {
	t.Helper()
	var runs []time.Duration
	for range 9 {
		start := time.Now()
		hosttest.TenantRead(t, f.Pool, tenantID, func(ctx context.Context, q *stddb.Queries) (int64, error) {
			return q.NaiveReceivablesOwed(ctx, tenantID)
		})
		runs = append(runs, time.Since(start))
	}
	slices.Sort(runs)
	t.Logf("NAIVE receivables over the source tables (19,000 invoices, no projection): median=%v max=%v", runs[len(runs)/2], runs[len(runs)-1])
}

func TestHTTP_HomeSummary_P95OnARealisticCompany(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, perfNow)
	t.Logf("PERF dataset: 20,000 orders over 291 days (about 3%% open), ~19,000 invoices and payments, ~2,700 still owed, ~5,000 consignment notes, 2,000 customers, 300 products, 1,500 batches, 3,000 reminders; the clock is %s", perfNow().Format(time.RFC3339))
	owner := f.RegisterAndLogin(t, "homeperf")
	seedPerfCompany(t, f, owner.TenantID, owner.MembershipID)
	hosttest.SeedPerfApprovals(t, f, owner.TenantID) // 2,100 waiting permission requests (review FG-I1)
	logNaiveReceivables(t, f, owner.TenantID)
	logFactTimings(t, f, owner.TenantID, owner.MembershipID)

	// A rep (review RG1-I3): the own orders scope over 80 of the 2,000 customers (about 800 orders),
	// with the dispatch permission so the office Home's notes are read inside the scope too.
	rep := f.CreateMember(t, owner, "perfrep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.GrantOverrides(t, owner.AccessToken, rep.MembershipID, []string{permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read}, nil)
	require.Equal(t, 80, crmtest.AssignUnassigned(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), rep.MembershipID, 80))
	// A team lead (review FG-M2): their team's orders and notes are read inside the leads of two
	// reports, 380 of the 2,000 customers (the rep above holds 80, the second 300).
	tl := f.CreateMember(t, owner, "perftl")
	f.AssignRole(t, owner.AccessToken, tl.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead))
	f.GrantOverrides(t, owner.AccessToken, tl.MembershipID, []string{permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read}, nil)
	rep2 := f.CreateMember(t, owner, "perfrep2")
	f.AssignRole(t, owner.AccessToken, rep2.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	for _, report := range []string{rep.MembershipID, rep2.MembershipID} {
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+report+"/manager", owner.AccessToken,
			identityports.AssignUserManagerRequest{ManagerID: tl.MembershipID}); r.Status != http.StatusOK {
			t.Fatalf("report -> team lead: %d %s", r.Status, r.Body)
		}
	}
	require.Equal(t, 300, crmtest.AssignUnassigned(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), rep2.MembershipID, 300))
	hosttest.OwnerExec(t, f.Pool, func(ctx context.Context, q *stddb.Queries) error { return q.AnalyzeDatabase(ctx) })
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	tlTok := f.LoginToken(t, tl.Email, tl.Password)

	for _, c := range []struct{ who, tok, kind string }{
		{"owner", owner.AccessToken, "owner"}, {"owner", owner.AccessToken, "office"}, {"owner", owner.AccessToken, "rep"}, {"owner", owner.AccessToken, "accounts"},
		{"rep", repTok, "rep"}, {"rep", repTok, "office"}, {"tl", tlTok, "office"}, {"tl", tlTok, "rep"},
	} {
		var samples []time.Duration
		var bytes int
		for i := range 220 {
			start := time.Now()
			st, body := f.HomeSummary(t, c.tok, c.kind)
			took := time.Since(start)
			require.Equal(t, http.StatusOK, st, string(body))
			if i >= 20 { // warm-up: plans, pool, caches
				samples = append(samples, took)
				bytes = len(body)
			}
			if i == 0 && c.who == "owner" && c.kind == "owner" { // the answer is the real one, not an empty Home
				// 2,100 requests wait: the Home reads one window of 100 and says the count is a floor
				for _, want := range []string{`"approvals":{"count":100,"count_capped":true`, `"top_products"`, `"label":"Product `, `"payments_age"`, `"campus"`, `"orders_month"`} {
					require.Contains(t, string(body), want)
				}
			}
			if i == 0 && c.who == "tl" && c.kind == "office" {
				require.Contains(t, string(body), `"scope":"team"`, "the team lead's Home reads inside the team's leads")
			}
			if i == 0 && c.who == "rep" && c.kind == "rep" {
				require.Contains(t, string(body), `"my_orders":{"items":[{`, "the rep's own orders are found")
				require.Contains(t, string(body), `"scope":"own"`)
			}
		}
		slices.Sort(samples)
		p50, p95, p99 := percentile(samples, 0.50), percentile(samples, 0.95), percentile(samples, 0.99)
		t.Logf("PERF who=%-5s kind=%-8s n=%d bytes=%d p50=%v p95=%v p99=%v max=%v", c.who, c.kind, len(samples), bytes, p50, p95, p99, samples[len(samples)-1])
		// Review RG1-M10: a wall-clock gate on a shared runner is noise. The owner's 150 ms target is
		// logged; the test fails only far past it (perfCeiling), where a missing index or an unbounded
		// read shows up as an order of magnitude, not as a noisy neighbour.
		if p95 >= perfBudget {
			t.Logf("PERF who=%s kind=%s p95 %v is over the %v target (gated at %v)", c.who, c.kind, p95, perfBudget, perfCeiling)
		}
		require.Less(t, p95, perfCeiling, "%s %s Home p95", c.who, c.kind)
	}
}
