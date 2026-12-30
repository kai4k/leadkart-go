// The manager widgets (PBI-37). They are opt-in: computed only when the caller's stored layout for
// the Home kind places them and does not hide them, so no other Home pays for them.

package query

import (
	"context"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	widgetTeamFollowUps = "team_follow_ups"
	widgetLeadPool      = "lead_pool"
	widgetHotNotCalled  = "hot_not_called"
	widgetLeadLoad      = "lead_load"
	widgetPipeline      = "pipeline"
	widgetLeaderboard   = "leaderboard"
	widgetTeamActivity  = "team_activity"

	permLeadsReadAll        = "crm.leads.read_all"
	permLeadsReadTeam       = "crm.leads.read_team"
	permLeadsReadUnassigned = "crm.leads.read_unassigned"
	permLeaderboard         = "reports.leaderboard.view"
	permTeamPerformance     = "reports.performance.view_team"

	activityRows = 2
)

// CRMBoard is what CRM states for the manager widgets, each inside the caller's lead scope.
type CRMBoard interface {
	TeamOverdue(ctx context.Context, tenantID tenancy.ID, s homefacts.OwnerScope, now time.Time, rows int) (homefacts.AssigneeCounts, error)
	LeadPool(ctx context.Context, tenantID tenancy.ID, dayStart time.Time) (homefacts.LeadPool, error)
	HotNotCalled(ctx context.Context, tenantID tenancy.ID, s homefacts.OwnerScope, before time.Time, rows int) (homefacts.HotLeads, error)
	LeadLoad(ctx context.Context, tenantID tenancy.ID, s homefacts.OwnerScope, rows int) (homefacts.AssigneeCounts, error)
	Pipeline(ctx context.Context, tenantID tenancy.ID, s homefacts.OwnerScope, from, until time.Time) (homefacts.Pipeline, error)
}

// Performance is what Analytics states for the manager widgets: its own leaderboard and
// scorecards, so the Home never computes them a second way.
type Performance interface {
	// Leaderboard ranks the company on sales over the days [from, to]; without names it answers
	// only the caller's own place.
	Leaderboard(ctx context.Context, tenantID tenancy.ID, caller string, from, to time.Time, names bool) (homefacts.Leaderboard, error)
	// TeamCalls answers each active member's calls of the day inside the scope.
	TeamCalls(ctx context.Context, tenantID tenancy.ID, caller string, scope leadscope.Scope, day time.Time) ([]homefacts.MemberCalls, error)
}

// ScopeFor resolves one of the caller's scopes, bound by the port and asked only when a widget needs it.
type ScopeFor func(ctx context.Context) (leadscope.Scope, error)

// MemberFigure is one member's count.
type MemberFigure struct {
	PersonID string `json:"person_id"` // the membership id, as on team_performance
	Name     string `json:"name"`
	Count    int64  `json:"count"`
	Drill    Drill  `json:"drill"`
}

// MemberFigures is a count with the members who hold most of it.
type MemberFigures struct {
	Total   int64          `json:"total"`
	Members []MemberFigure `json:"members"`
	Drill   Drill          `json:"drill"`
}

// LeadPool is the unassigned open leads.
type LeadPool struct {
	Count    int64  `json:"count"`
	NewToday int64  `json:"new_today"`
	OldestAt string `json:"oldest_at,omitzero"`
	Drill    Drill  `json:"drill"`
}

// HotNotCalled is the hot open leads not called today or yesterday.
type HotNotCalled struct {
	Count int64     `json:"count"`
	Items []HotLead `json:"items"`
	Drill Drill     `json:"drill"`
}

// HotLead is one of them; LastContactedAt is absent for a lead never called.
type HotLead struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	City            string `json:"city,omitzero"`
	Stage           string `json:"stage"`
	LastContactedAt string `json:"last_contacted_at,omitzero"`
}

// Pipeline is the open leads by stage, and those closed in the period. Lost has no drill: the
// lead list has no lost-date filter.
type Pipeline struct {
	Open      []StageFigure `json:"open"`
	Converted Figure        `json:"converted"`
	Lost      int64         `json:"lost"`
}

// StageFigure is one open stage.
type StageFigure struct {
	Stage string `json:"stage"`
	Count int64  `json:"count"`
	Drill Drill  `json:"drill"`
}

// Figure is a number and its list.
type Figure struct {
	Count int64 `json:"count"`
	Drill Drill `json:"drill"`
}

// Leaderboard is the period's sales ranking: its top and the caller's place.
type Leaderboard struct {
	Metric  string  `json:"metric"`
	Entries []Place `json:"entries"`
	Me      *Place  `json:"me,omitzero"`
	Of      int     `json:"of"`
	Drill   Drill   `json:"drill"`
}

// Place is one place on the leaderboard.
type Place struct {
	Rank       int    `json:"rank"`
	PersonID   string `json:"person_id"`
	Name       string `json:"name"`
	ValuePaise int64  `json:"value_paise"`
}

// TeamActivity is today's calls, the members with the lowest connected rate first.
type TeamActivity struct {
	Members []MemberCalls `json:"members"`
	Drill   Drill         `json:"drill"`
}

// MemberCalls is one member's calls today.
type MemberCalls struct {
	PersonID  string `json:"person_id"`
	Name      string `json:"name"`
	Calls     int64  `json:"calls"`
	Connected int64  `json:"connected"`
	Drill     Drill  `json:"drill"`
}

type extraCall struct {
	q   Query
	clk clock
}

type extraWidget struct {
	key     string
	allowed func(has func(string) bool) bool
	compute func(ctx context.Context, h SummaryHandler, c extraCall, w *Widgets) error
}

func anyone(func(string) bool) bool { return true }

func teamTier(has func(string) bool) bool {
	return has(permLeadsReadTeam) || has(permLeadsReadAll)
}

// extraWidgets is every opt-in widget, in the order `addable` lists them. The pipeline and the
// leaderboard show anyone their own figures, so they need no permission.
var extraWidgets = []extraWidget{
	{widgetTeamFollowUps, teamTier, teamFollowUps},
	{widgetLeadPool, func(has func(string) bool) bool { return has(permLeadsReadUnassigned) }, leadPool},
	{widgetHotNotCalled, teamTier, hotNotCalled},
	{widgetLeadLoad, teamTier, leadLoad},
	{widgetPipeline, anyone, pipeline},
	{widgetLeaderboard, anyone, leaderboard},
	{widgetTeamActivity, func(has func(string) bool) bool { return has(permTeamPerformance) }, teamActivity},
}

// ownerDefaults are on the owner's board until the owner arranges it.
var ownerDefaults = []string{widgetPipeline, widgetLeaderboard}

// extras reads the caller's layout, then computes the opt-in widgets it places.
func (h SummaryHandler) extras(ctx context.Context, q Query, clk clock, s *Summary) error {
	var placed func(string) bool
	if q.NoLayout {
		placed = func(string) bool { return false }
	} else {
		m, err := h.layouts.GetByKeys(ctx, q.TenantID, q.MembershipID, string(q.Kind))
		if err != nil {
			return wrap("layout", err)
		}
		view := layoutView(m)
		s.Layout = &view
		placed = func(key string) bool {
			if view.Reset {
				return q.Kind == KindOwner && slices.Contains(ownerDefaults, key)
			}
			return m.Layout().Listed(key) && !slices.Contains(view.Hidden, key)
		}
	}
	group, gctx := errgroup.WithContext(ctx)
	group.SetLimit(fanOut)
	c := extraCall{q: q, clk: clk}
	for _, e := range extraWidgets {
		if !e.allowed(q.Has) {
			continue
		}
		s.Addable = append(s.Addable, e.key)
		if placed(e.key) {
			group.Go(func() error { return wrap(e.key, e.compute(gctx, h, c, &s.Widgets)) })
		}
	}
	if err := group.Wait(); err != nil {
		return err
	}
	drillPeriod(&s.Widgets, clk.period)
	return nil
}

// drillPeriod links each period figure to the list behind it; sales against targets start on a
// month (targetDay).
func drillPeriod(w *Widgets, p window) {
	to := civil(p.toDay)
	report := func(name string, from time.Time) Drill {
		return drill("reports", "report", name, "from", civil(from), "to", to)
	}
	if v := w.OrdersMonth; v != nil {
		v.Drill = drill("orders", "placed_from", civil(p.fromDay), "placed_to", to)
	}
	if v := w.Collections; v != nil {
		v.Drill = report("collections", p.fromDay)
	}
	if v := w.TopProducts; v != nil {
		v.Drill = report("sales-lines", p.fromDay)
	}
	if v := w.SalesTarget; v != nil {
		v.Drill = report("sales-registers", p.targetDay)
	}
	if v := w.Target; v != nil {
		v.Drill = report("sales-registers", p.targetDay)
	}
	if v := w.TeamPerformance; v != nil {
		v.Drill = report("sales-registers", p.targetDay)
	}
}

// ownerScope is the caller's lead scope as the CRM lists read it; unbound, it reaches nothing.
func (c extraCall) ownerScope(ctx context.Context) (homefacts.OwnerScope, error) {
	var s leadscope.Scope
	if c.q.LeadScope != nil {
		var err error
		if s, err = c.q.LeadScope(ctx); err != nil {
			return homefacts.OwnerScope{}, err
		}
	}
	members, restricted := s.LeadFilter()
	return homefacts.OwnerScope{Restricted: restricted, Members: members, Pool: restricted && s.SeesUnassigned()}, nil
}

// figures names the members of a per-assignee count.
func (h SummaryHandler) figures(ctx context.Context, tenant tenancy.ID, in homefacts.AssigneeCounts, list Drill) (*MemberFigures, error) {
	ids := make([]string, 0, len(in.Rows))
	for _, r := range in.Rows {
		ids = append(ids, r.MembershipID)
	}
	names, err := h.identity.MemberNames(ctx, tenant, ids)
	if err != nil {
		return nil, err
	}
	out := &MemberFigures{Total: in.Total, Members: []MemberFigure{}, Drill: list}
	for _, r := range in.Rows {
		out.Members = append(out.Members, MemberFigure{PersonID: r.MembershipID, Name: names[r.MembershipID].Name, Count: r.Count, Drill: list.of(r.MembershipID)})
	}
	return out, nil
}

func teamFollowUps(ctx context.Context, h SummaryHandler, c extraCall, w *Widgets) error {
	s, err := c.ownerScope(ctx)
	if err != nil {
		return err
	}
	got, err := h.board.TeamOverdue(ctx, c.q.TenantID, s, c.clk.started, teamRows)
	if err != nil {
		return err
	}
	w.TeamFollowUps, err = h.figures(ctx, c.q.TenantID, got, drill("follow_ups", "due", "overdue"))
	return err
}

func leadLoad(ctx context.Context, h SummaryHandler, c extraCall, w *Widgets) error {
	s, err := c.ownerScope(ctx)
	if err != nil {
		return err
	}
	got, err := h.board.LeadLoad(ctx, c.q.TenantID, s, teamRows)
	if err != nil {
		return err
	}
	w.LeadLoad, err = h.figures(ctx, c.q.TenantID, got, openLeads())
	return err
}

func leadPool(ctx context.Context, h SummaryHandler, c extraCall, w *Widgets) error {
	got, err := h.board.LeadPool(ctx, c.q.TenantID, c.clk.dayStart)
	if err != nil {
		return err
	}
	out := &LeadPool{Count: got.Count, NewToday: got.NewToday, Drill: openLeads("owner", "none")}
	if got.Oldest != nil {
		out.OldestAt = got.Oldest.In(c.clk.loc).Format(time.RFC3339)
	}
	w.LeadPool = out
	return nil
}

func hotNotCalled(ctx context.Context, h SummaryHandler, c extraCall, w *Widgets) error {
	s, err := c.ownerScope(ctx)
	if err != nil {
		return err
	}
	// Not called today or yesterday: the same instant the lead list cuts `not_contacted_since` at.
	got, err := h.board.HotNotCalled(ctx, c.q.TenantID, s, c.clk.dayStart.AddDate(0, 0, -1), HomeListRows)
	if err != nil {
		return err
	}
	out := &HotNotCalled{Count: got.Count, Items: []HotLead{},
		Drill: openLeads("temperature", "hot", "not_contacted_since", civil(c.clk.today.AddDate(0, 0, -1)))}
	for _, l := range got.Rows {
		item := HotLead{ID: l.ID, Name: l.Name, City: l.City, Stage: l.Stage}
		if l.LastContacted != nil {
			item.LastContactedAt = l.LastContacted.In(c.clk.loc).Format(time.RFC3339)
		}
		out.Items = append(out.Items, item)
	}
	w.HotNotCalled = out
	return nil
}

func pipeline(ctx context.Context, h SummaryHandler, c extraCall, w *Widgets) error {
	s, err := c.ownerScope(ctx)
	if err != nil {
		return err
	}
	p := c.clk.period
	got, err := h.board.Pipeline(ctx, c.q.TenantID, s, p.from, p.until)
	if err != nil {
		return err
	}
	out := &Pipeline{Lost: got.Lost, Open: []StageFigure{},
		Converted: Figure{Count: got.Converted, Drill: drill("leads", "converted_from", civil(p.fromDay), "converted_to", civil(p.toDay))}}
	for _, stage := range openStages {
		f := StageFigure{Stage: stage, Drill: drill("leads", "stage", stage)}
		for _, n := range got.Open {
			if n.State == stage {
				f.Count = n.Count
			}
		}
		out.Open = append(out.Open, f)
	}
	w.Pipeline = out
	return nil
}

func leaderboard(ctx context.Context, h SummaryHandler, c extraCall, w *Widgets) error {
	got, err := h.performance.Leaderboard(ctx, c.q.TenantID, c.q.MembershipID, c.clk.period.fromDay, c.clk.period.toDay, c.q.Has(permLeaderboard))
	if err != nil {
		return err
	}
	place := func(r homefacts.Ranking) Place {
		return Place{Rank: r.Rank, PersonID: r.MembershipID, Name: r.Name, ValuePaise: r.Value}
	}
	out := &Leaderboard{Metric: "sales", Entries: []Place{}, Of: got.Of, Drill: drill("reports", "report", "leaderboard", "metric", "sales", "from", civil(c.clk.period.fromDay), "to", civil(c.clk.period.toDay))}
	for _, r := range got.Entries {
		out.Entries = append(out.Entries, place(r))
	}
	if got.Me != nil {
		me := place(*got.Me)
		out.Me = &me
	}
	w.Leaderboard = out
	return nil
}

func teamActivity(ctx context.Context, h SummaryHandler, c extraCall, w *Widgets) error {
	var scope leadscope.Scope // unbound reaches nothing
	if c.q.TeamScope != nil {
		var err error
		if scope, err = c.q.TeamScope(ctx); err != nil {
			return err
		}
	}
	got, err := h.performance.TeamCalls(ctx, c.q.TenantID, c.q.MembershipID, scope, c.clk.today)
	if err != nil {
		return err
	}
	// Lowest connected rate first: a.Connected/a.Calls < b.Connected/b.Calls, nobody called first.
	slices.SortStableFunc(got, func(a, b homefacts.MemberCalls) int {
		return int(a.Connected*max(b.Calls, 1) - b.Connected*max(a.Calls, 1))
	})
	today := civil(c.clk.today)
	list := drill("calls", "from", today, "to", today)
	out := &TeamActivity{Members: []MemberCalls{}, Drill: list}
	for _, m := range head(got, activityRows) {
		out.Members = append(out.Members, MemberCalls{PersonID: m.MembershipID, Name: m.Name, Calls: m.Calls, Connected: m.Connected, Drill: list.of(m.MembershipID)})
	}
	w.TeamActivity = out
	return nil
}
