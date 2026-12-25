// performance_http.go — scorecards, leaderboard and growth (PBI-36).

package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/app"
	"github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	errCodeInvalidBoard  = "invalid_board"
	errCodeInvalidMetric = "invalid_metric"
	errCodeInvalidFilter = "invalid_filter"
)

const (
	boardCompany = "company"
	boardTeam    = "team"

	defaultBoardLimit = 5
	maxBoardLimit     = 20
	maxGrowthMonths   = 36
	monthLayout       = "2006-01"
)

// performanceScope is the members whose figures the caller may read: all for an admin, their tree
// with view_team, else themselves.
func performanceScope(ctx context.Context, a app.Application) (leadscope.Scope, string, error) {
	p := permission.IdentityPermissions
	scope, err := authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.Meta.TenantAdmin, ReadTeam: p.Reports.Performance.ViewTeam})
	caller := ""
	if c, ok := authn.ClaimsFromContext(ctx); ok {
		caller = c.MembershipID
	}
	return scope, caller, err
}

// periodAndCompare reads from, to and compare; it writes the problem itself when it refuses.
func periodAndCompare(w http.ResponseWriter, r *http.Request) (period reportperiod.Period, compare *reportperiod.Period, mode string, ok bool) {
	q := r.URL.Query()
	period, refusal := tablehttp.ParsePeriod(q)
	if refusal != nil {
		refusal.Write(w)
		return period, nil, "", false
	}
	switch mode = q.Get("compare"); mode {
	case "":
	case tablehttp.ComparePreviousPeriod:
		before := period.Previous()
		compare = &before
	case tablehttp.ComparePreviousYear:
		before := period.PreviousYear()
		compare = &before
	default:
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, tablehttp.CodeInvalidCompare, map[string][]string{"compare": {"not_allowed"}})
		return period, nil, "", false
	}
	return period, compare, mode, true
}

func metricsOf(c activity.Counts) map[string]int64 {
	return map[string]int64{
		"calls": c.Calls, "connected": c.CallsConnected, "leads_touched": c.LeadsTouched, "leads_converted": c.Conversions,
		"followups_due": c.FollowupsDue, "followups_on_time": c.FollowupsOnTime, "followups_late": c.FollowupsLate,
		"followups_missed": c.FollowupsMissed, "quotations": c.Quotations, "orders": c.Orders, "orders_paise": c.OrdersPaise,
		"invoiced_paise": c.InvoicedPaise, "credited_paise": c.CreditedPaise, "net_invoiced_paise": query.NetInvoicedPaise(c),
		"collected_paise": c.CollectionsPaise, "new_customers": c.NewCustomers, "tasks_completed": c.TasksCompleted,
	}
}

type scorecardNodeDto struct {
	MembershipID     string           `json:"membership_id"`
	PersonID         string           `json:"person_id"`
	Name             string           `json:"name"`
	ReportsTo        string           `json:"reports_to,omitempty"`
	Depth            int              `json:"depth"`
	Active           bool             `json:"active"`
	Left             bool             `json:"left"`
	Own              map[string]int64 `json:"own"`
	Team             map[string]int64 `json:"team"`
	CompareOwn       map[string]int64 `json:"compare_own,omitzero"`
	CompareTeam      map[string]int64 `json:"compare_team,omitzero"`
	SalesTargetPaise *int64           `json:"sales_target_paise,omitzero"`
	ActivityTargets  map[string]int64 `json:"activity_targets"`
	AchievedBps      map[string]int64 `json:"achieved_bps"`
	// Spark is the net invoiced paise of each bucket, the member's own.
	Spark []int64 `json:"spark"`
}

type periodDto struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func periodOf(p reportperiod.Period) periodDto {
	return periodDto{From: p.From.Format(time.DateOnly), To: p.To.Format(time.DateOnly)}
}

type scorecardsDto struct {
	periodDto
	ComparePeriod *periodDto         `json:"compare_period,omitzero"`
	Basis         string             `json:"basis"`
	SparkBucket   string             `json:"spark_bucket"`
	Nodes         []scorecardNodeDto `json:"nodes"`
}

type memberDto struct {
	MembershipID string `json:"membership_id"`
	Name         string `json:"name"`
	Active       bool   `json:"active"`
	Left         bool   `json:"left"`
}

type seriesPointDto struct {
	Start            string `json:"start"`
	Calls            int64  `json:"calls"`
	Connected        int64  `json:"connected"`
	NetInvoicedPaise int64  `json:"net_invoiced_paise"`
	CollectedPaise   int64  `json:"collected_paise"`
	Orders           int64  `json:"orders"`
	LeadsConverted   int64  `json:"leads_converted"`
}

type seriesDto struct {
	Bucket string           `json:"bucket"`
	Points []seriesPointDto `json:"points"`
}

type memberScorecardDto struct {
	periodDto
	ComparePeriod        *periodDto       `json:"compare_period,omitzero"`
	Basis                string           `json:"basis"`
	Member               memberDto        `json:"member"`
	Metrics              map[string]int64 `json:"metrics"`
	Compare              map[string]int64 `json:"compare,omitzero"`
	SalesTargetPaise     *int64           `json:"sales_target_paise,omitzero"`
	ActivityTargets      map[string]int64 `json:"activity_targets"`
	AchievedBps          map[string]int64 `json:"achieved_bps"`
	OpenOverdueFollowUps int64            `json:"open_overdue_follow_ups"`
	Series               seriesDto        `json:"series"`
}

func handleScorecards(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOf(w, r)
		if !ok {
			return
		}
		period, compare, _, ok := periodAndCompare(w, r)
		if !ok {
			return
		}
		root := r.URL.Query().Get("root")
		if root != "" {
			if root, ok = authn.CanonicalID(root); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMemberID, "root must be a UUID")
				return
			}
		}
		scope, caller, err := performanceScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "scorecards: scope", err)
			return
		}
		got, err := a.Queries.GetScorecards.Handle(r.Context(), query.GetScorecardsQuery{
			TenantID: tid, CallerID: caller, Scope: scope, Root: root, Period: period, Compare: compare,
		})
		if err != nil {
			writeMemberError(w, log, r, "scorecards", err)
			return
		}
		out := scorecardsDto{periodDto: periodOf(period), Basis: got.Basis, SparkBucket: query.BucketSize(period), Nodes: []scorecardNodeDto{}}
		if compare != nil {
			before := periodOf(*compare)
			out.ComparePeriod = &before
		}
		for _, n := range got.Nodes {
			node := scorecardNodeDto{
				MembershipID: n.MembershipID, PersonID: n.PersonID, Name: n.Name, ReportsTo: n.ReportsTo, Depth: n.Depth,
				Active: n.Active, Left: n.Left, Own: metricsOf(n.Own), Team: metricsOf(n.Team),
				SalesTargetPaise: n.SalesTargetPaise, ActivityTargets: n.Targets, AchievedBps: n.AchievedBps, Spark: []int64{},
			}
			if compare != nil {
				node.CompareOwn, node.CompareTeam = metricsOf(n.CompareOwn), metricsOf(n.CompareTeam)
			}
			for _, c := range query.Series(period, n.Days) {
				node.Spark = append(node.Spark, query.NetInvoicedPaise(c))
			}
			out.Nodes = append(out.Nodes, node)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func writeMemberError(w http.ResponseWriter, log *slog.Logger, r *http.Request, what string, err error) {
	if errors.Is(err, query.ErrMemberNotFound) {
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeMemberNotFound, "no such member among those you may read")
		return
	}
	internal(w, log, r, what, err)
}

func handleMemberScorecard(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOf(w, r)
		if !ok {
			return
		}
		id, ok := authn.CanonicalID(r.PathValue("membershipId"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMemberID, "membership_id must be a UUID")
			return
		}
		period, compare, _, ok := periodAndCompare(w, r)
		if !ok {
			return
		}
		scope, caller, err := performanceScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "member scorecard: scope", err)
			return
		}
		got, err := a.Queries.GetMemberScorecard.Handle(r.Context(), query.GetMemberScorecardQuery{
			TenantID: tid, CallerID: caller, Scope: scope, MembershipID: id, Period: period, Compare: compare,
		})
		if err != nil {
			writeMemberError(w, log, r, "member scorecard", err)
			return
		}
		out := memberScorecardDto{
			periodDto: periodOf(period), Basis: got.Basis,
			Member:  memberDto{MembershipID: got.MembershipID, Name: got.Name, Active: got.Active, Left: got.Left},
			Metrics: metricsOf(got.Own), SalesTargetPaise: got.SalesTargetPaise, ActivityTargets: got.Targets,
			AchievedBps: got.AchievedBps, OpenOverdueFollowUps: got.OpenOverdueFollowUps,
			Series: seriesDto{Bucket: query.BucketSize(period), Points: []seriesPointDto{}},
		}
		if compare != nil {
			before := periodOf(*compare)
			out.ComparePeriod, out.Compare = &before, metricsOf(got.CompareOwn)
		}
		starts := query.BucketStarts(period)
		for i, c := range query.Series(period, got.Days) {
			out.Series.Points = append(out.Series.Points, seriesPointDto{
				Start: starts[i].Format(time.DateOnly), Calls: c.Calls, Connected: c.CallsConnected,
				NetInvoicedPaise: query.NetInvoicedPaise(c), CollectedPaise: c.CollectionsPaise,
				Orders: c.Orders, LeadsConverted: c.Conversions,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

type leaderboardEntryDto struct {
	Rank         int    `json:"rank"`
	MembershipID string `json:"membership_id"`
	Name         string `json:"name"`
	Value        int64  `json:"value"`
}

type ownPlaceDto struct {
	Rank  int   `json:"rank"`
	Of    int   `json:"of"`
	Value int64 `json:"value"`
}

type leaderboardDto struct {
	periodDto
	Metric  string                `json:"metric"`
	Board   string                `json:"board"`
	Basis   string                `json:"basis"`
	Entries []leaderboardEntryDto `json:"entries"`
	Me      *ownPlaceDto          `json:"me"`
}

func handleLeaderboard(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOf(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		period, refusal := tablehttp.ParsePeriod(q)
		if refusal != nil {
			refusal.Write(w)
			return
		}
		limit := defaultBoardLimit
		if raw := q.Get("limit"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > maxBoardLimit {
				httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, map[string][]string{"limit": {"not_allowed"}})
				return
			}
			limit = n
		}
		p := permission.IdentityPermissions.Reports
		board := q.Get("board")
		if board == "" {
			board = boardCompany
		}
		if board != boardCompany && (board != boardTeam || !authn.Satisfies(r.Context(), p.Performance.ViewTeam)) {
			httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidBoard, map[string][]string{"board": {"not_allowed"}})
			return
		}
		scope, caller, err := performanceScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "leaderboard: scope", err)
			return
		}
		// the company board ranks everyone for whoever may see a board at all
		if board == boardCompany {
			scope = leadscope.All()
		}
		got, err := a.Queries.GetLeaderboard.Handle(r.Context(), query.GetLeaderboardQuery{
			TenantID: tid, CallerID: caller, Scope: scope, Metric: q.Get("metric"), Period: period, Limit: limit,
			Names: authn.Satisfies(r.Context(), p.Leaderboard.View),
		})
		if errors.Is(err, query.ErrInvalidMetric) {
			httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidMetric, map[string][]string{"metric": {"not_allowed"}})
			return
		}
		if err != nil {
			internal(w, log, r, "leaderboard", err)
			return
		}
		out := leaderboardDto{periodDto: periodOf(period), Metric: q.Get("metric"), Board: board, Basis: got.Basis, Entries: []leaderboardEntryDto{}}
		for _, e := range got.Entries {
			out.Entries = append(out.Entries, leaderboardEntryDto(e))
		}
		if got.Me != nil {
			out.Me = &ownPlaceDto{Rank: got.Me.Rank, Of: got.Of, Value: got.Me.Value}
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

type growthRowDto struct {
	Month   string           `json:"month"`
	Metrics map[string]int64 `json:"metrics"`
}

type growthDto struct {
	Basis         string            `json:"basis"`
	Rows          []growthRowDto    `json:"rows"`
	CompareMonths []growthRowDto    `json:"compare_months,omitzero"`
	Totals        map[string]int64  `json:"totals"`
	CompareTotals map[string]int64  `json:"compare_totals,omitzero"`
	MoMBps        map[string]*int64 `json:"mom_bps"`
	YoYBps        map[string]*int64 `json:"yoy_bps"`
}

func growthRows(rows []query.GrowthRow) []growthRowDto {
	var out []growthRowDto
	for _, r := range rows {
		out = append(out, growthRowDto{Month: r.Month.Format(monthLayout), Metrics: r.Metrics})
	}
	return out
}

func monthsBetween(first, last time.Time) []time.Time {
	var out []time.Time
	for m := first; !m.After(last) && len(out) <= maxGrowthMonths; m = m.AddDate(0, 1, 0) {
		out = append(out, m)
	}
	return out
}

// growthQuery reads either fy[&compare_fy] or from_month&to_month[&compare=previous_year]; it writes
// the problem itself when it refuses.
func growthQuery(w http.ResponseWriter, r *http.Request, tid tenancy.ID) (query.GetGrowthQuery, bool) {
	q := r.URL.Query()
	out := query.GetGrowthQuery{TenantID: tid}
	bad := func(code, field string) (query.GetGrowthQuery, bool) {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, code, map[string][]string{field: {"not_allowed"}})
		return out, false
	}
	year := func(field string) ([]time.Time, bool) {
		first, last, err := reportperiod.ParseFinancialYear(q.Get(field))
		if err != nil {
			return nil, false
		}
		return monthsBetween(first, last), true
	}
	if q.Get("fy") != "" {
		var ok bool
		if out.Months, ok = year("fy"); !ok {
			return bad(errCodeInvalidPeriod, "fy")
		}
		if q.Get("compare_fy") != "" {
			if out.Compare, ok = year("compare_fy"); !ok {
				return bad(errCodeInvalidPeriod, "compare_fy")
			}
		}
		return out, true
	}
	first, err := time.Parse(monthLayout, q.Get("from_month"))
	if err != nil {
		return bad(errCodeInvalidPeriod, "from_month")
	}
	last, err := time.Parse(monthLayout, q.Get("to_month"))
	if err != nil || last.Before(first) {
		return bad(errCodeInvalidPeriod, "to_month")
	}
	out.Months = monthsBetween(first, last)
	if len(out.Months) > maxGrowthMonths {
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, reportperiod.CodePeriodTooLong, "ask for at most 36 months")
		return out, false
	}
	switch q.Get("compare") {
	case "":
	case tablehttp.ComparePreviousYear:
		for _, m := range out.Months {
			out.Compare = append(out.Compare, m.AddDate(-1, 0, 0))
		}
	default:
		return bad(tablehttp.CodeInvalidCompare, "compare")
	}
	return out, true
}

func handleGrowth(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOf(w, r)
		if !ok {
			return
		}
		ask, ok := growthQuery(w, r, tid)
		if !ok {
			return
		}
		got, err := a.Queries.GetGrowth.Handle(r.Context(), ask)
		if err != nil {
			internal(w, log, r, "growth", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, growthDto{
			Basis: got.Basis, Rows: growthRows(got.Rows), CompareMonths: growthRows(got.Compare),
			Totals: got.Totals, CompareTotals: got.CompareTotals, MoMBps: got.MoMBps, YoYBps: got.YoYBps,
		})
	})
}
