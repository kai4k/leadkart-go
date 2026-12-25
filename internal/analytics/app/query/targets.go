// Package query holds the analytics read use cases.
package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TeamReader reads the reporting tree a team scope or reach is cut from.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// PlanLister reads the stored plans.
type PlanLister interface {
	// ListByPeriods returns the stored plans of the months.
	ListByPeriods(ctx context.Context, tenantID tenancy.ID, periods []string) ([]*activitytarget.Plan, error)
}

// ErrInvalidPeriod is a period that is neither a month (YYYY-MM) nor a quarter (YYYY-Qn).
var ErrInvalidPeriod = errors.New("analytics targets: invalid period")

// GetActivityTargetsQuery asks for the grid of one month or quarter.
type GetActivityTargetsQuery struct {
	TenantID tenancy.ID
	CallerID string
	Scope    leadscope.Scope
	Reach    leadscope.Reach
	// Period is YYYY-MM, or YYYY-Qn where YYYY is the Indian financial year's first year.
	Period string
}

// TargetsView is the grid, its members as a reporting forest in preorder.
type TargetsView struct {
	Period  string
	Months  []string
	Members []MemberView
}

// MemberView is one row. Version is 0 for a quarter and for a month with no plan yet.
type MemberView struct {
	MembershipID string
	Name         string
	ReportsTo    string
	Depth        int
	CanSet       bool
	Version      int
	Targets      map[string]int64
	Achieved     map[string]int64
}

// GetActivityTargetsHandler reads the grid.
type GetActivityTargetsHandler struct {
	plans  PlanLister
	people activitytarget.MemberLister
	facts  activity.Store
	offset func(ctx context.Context, tenantID tenancy.ID) (int, error)
	now    func() time.Time
}

// NewGetActivityTargetsHandler wires the handler. offset answers the company's business-day offset
// from UTC in minutes.
func NewGetActivityTargetsHandler(
	plans PlanLister, people activitytarget.MemberLister, facts activity.Store,
	offset func(ctx context.Context, tenantID tenancy.ID) (int, error), now func() time.Time,
) GetActivityTargetsHandler {
	if plans == nil || people == nil || facts == nil || offset == nil || now == nil {
		panic("query: NewGetActivityTargetsHandler plans, people, facts, offset and clock required")
	}
	return GetActivityTargetsHandler{plans: plans, people: people, facts: facts, offset: offset, now: now}
}

// parsePeriod answers the months a period spans, first first.
func parsePeriod(s string) ([]time.Time, error) {
	if year, q, ok := strings.Cut(s, "-Q"); ok {
		y, err := strconv.Atoi(year)
		n, qerr := strconv.Atoi(q)
		if err != nil || qerr != nil || len(year) != 4 || len(q) != 1 || n < 1 || n > 4 {
			return nil, ErrInvalidPeriod
		}
		// Q1 is April to June; Q4 falls in the next calendar year (time.Date carries the month over).
		first := time.Date(y, time.Month(1+3*n), 1, 0, 0, 0, 0, time.UTC)
		return []time.Time{first, first.AddDate(0, 1, 0), first.AddDate(0, 2, 0)}, nil
	}
	m, err := activitytarget.ParsePeriod(s)
	if err != nil {
		return nil, ErrInvalidPeriod
	}
	return []time.Time{m}, nil
}

// Handle reads.
func (h GetActivityTargetsHandler) Handle(ctx context.Context, q GetActivityTargetsQuery) (TargetsView, error) {
	months, err := parsePeriod(q.Period)
	if err != nil {
		return TargetsView{}, err
	}
	out := TargetsView{Period: q.Period, Members: []MemberView{}}
	for _, m := range months {
		out.Months = append(out.Months, m.Format(activitytarget.PeriodLayout))
	}
	all := q.Scope.Unrestricted()
	if !all && q.Scope.MemberCount() == 0 {
		return out, nil
	}
	people, err := h.people.Members(ctx, q.TenantID, q.Scope.Members(), all)
	if err != nil {
		return TargetsView{}, fmt.Errorf("analytics targets: members: %w", err)
	}
	plans, err := h.plans.ListByPeriods(ctx, q.TenantID, out.Months)
	if err != nil {
		return TargetsView{}, fmt.Errorf("analytics targets: plans: %w", err)
	}
	achieved, err := h.achieved(ctx, q.TenantID, months[0], months[len(months)-1].AddDate(0, 1, 0))
	if err != nil {
		return TargetsView{}, err
	}
	month := len(months) == 1 && !strings.Contains(q.Period, "-Q")
	targets, versions := sumPlans(plans, month)
	byID := make(map[string]*MemberView, len(people))
	for _, p := range people {
		id := p.MembershipID
		got := achievedOf(achieved[id])
		// A leaver stays while the period holds a target or a result of theirs.
		if !p.Active && targets[id] == nil && got == nil {
			continue
		}
		n := &MemberView{
			MembershipID: id, Name: p.Name, ReportsTo: p.ReportsTo, Version: versions[id],
			Targets: targets[id], Achieved: got,
			CanSet: month && id != q.CallerID && q.Reach.Covers(id, p.Rank) && (p.Active || targets[id] != nil),
		}
		if n.Targets == nil {
			n.Targets = map[string]int64{}
		}
		if n.Achieved == nil {
			n.Achieved = map[string]int64{}
		}
		byID[id] = n
	}
	out.Members = preorder(byID, q.CallerID)
	return out, nil
}

// sumPlans adds each member's months together; a version is answered only for a single month.
func sumPlans(plans []*activitytarget.Plan, month bool) (targets map[string]map[string]int64, versions map[string]int) {
	targets, versions = map[string]map[string]int64{}, map[string]int{}
	for _, p := range plans {
		id := p.MembershipID()
		if targets[id] == nil {
			targets[id] = map[string]int64{}
		}
		for k, v := range p.Targets() {
			targets[id][k] += v
		}
		if month {
			versions[id] = p.Version()
		}
	}
	return targets, versions
}

// achieved sums each member's counts over the business days of [from, to).
func (h GetActivityTargetsHandler) achieved(ctx context.Context, tenantID tenancy.ID, from, to time.Time) (map[string]activity.Counts, error) {
	off, err := h.offset(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("analytics targets: policy: %w", err)
	}
	facts, err := h.facts.ListByWindow(ctx, tenantID, expiry.DayStart(from, off), expiry.DayStart(to, off))
	if err != nil {
		return nil, fmt.Errorf("analytics targets: facts: %w", err)
	}
	sum := map[string]activity.Counts{}
	for _, d := range activity.Tally(facts, off, from, to.AddDate(0, 0, -1), expiry.BusinessDay(h.now(), off)) {
		c := sum[d.MemberID]
		c.Merge(d.Counts)
		sum[d.MemberID] = c
	}
	return sum, nil
}

// achievedOf is the counts under their target's metric names; nil when there is nothing.
func achievedOf(c activity.Counts) map[string]int64 {
	out := map[string]int64{}
	for metric, v := range map[string]int64{
		activitytarget.Calls:            c.Calls,
		activitytarget.ConnectedCalls:   c.CallsConnected,
		activitytarget.NewCustomers:     c.NewCustomers,
		activitytarget.CollectionsPaise: c.CollectionsPaise,
		activitytarget.Quotations:       c.Quotations,
		activitytarget.Orders:           c.Orders,
	} {
		if v != 0 {
			out[metric] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// preorder lays the members out as a reporting forest: the caller's tree first, then by name.
// A member whose manager is not shown is a root.
func preorder(byID map[string]*MemberView, caller string) []MemberView {
	children := map[string][]*MemberView{}
	var roots []*MemberView
	for id, n := range byID {
		if _, ok := byID[n.ReportsTo]; ok && n.ReportsTo != id {
			children[n.ReportsTo] = append(children[n.ReportsTo], n)
		} else {
			roots = append(roots, n)
		}
	}
	order := func(a, b *MemberView) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.MembershipID, b.MembershipID))
	}
	slices.SortFunc(roots, func(a, b *MemberView) int {
		if (a.MembershipID == caller) != (b.MembershipID == caller) {
			if a.MembershipID == caller {
				return -1
			}
			return 1
		}
		return order(a, b)
	})
	out := make([]MemberView, 0, len(byID))
	var walk func(n *MemberView, depth int)
	walk = func(n *MemberView, depth int) {
		n.Depth = depth
		out = append(out, *n)
		slices.SortFunc(children[n.MembershipID], order)
		for _, c := range children[n.MembershipID] {
			walk(c, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	return out
}
