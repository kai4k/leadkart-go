package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrMemberNotFound is a member who does not exist or whom the caller's scope does not show.
var ErrMemberNotFound = errors.New("analytics performance: member not found")

// The sizes of a spark or series bucket.
const (
	BucketDay   = "day"
	BucketWeek  = "week"
	BucketMonth = "month"
)

// salesTargetChunk is the most months one read of the sales targets covers.
const salesTargetChunk = 12

// Reads is what the performance queries read.
type Reads struct {
	Facts  activity.Store
	Plans  PlanLister
	People activitytarget.MemberLister
	// Sellers answers which of the members sell.
	Sellers func(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]bool, error)
	// Basis is the company's targets basis, billed or booked.
	Basis func(ctx context.Context, tenantID tenancy.ID) (string, error)
	// SalesTargets sums the sales targets of the scope's members over the months from..to (at most 12).
	SalesTargets func(ctx context.Context, tenantID tenancy.ID, scope leadscope.Scope, from, to time.Time) (map[string]int64, error)
	// Offset is the company's business-day offset from UTC, in minutes.
	Offset func(ctx context.Context, tenantID tenancy.ID) (int, error)
	Now    func() time.Time
}

func (r Reads) check() Reads {
	if r.Facts == nil || r.Plans == nil || r.People == nil || r.Sellers == nil || r.Basis == nil || r.SalesTargets == nil || r.Offset == nil || r.Now == nil {
		panic("query: every performance read is required")
	}
	return r
}

// clock is the company's offset and today's business day.
func (r Reads) clock(ctx context.Context, tenantID tenancy.ID) (offset int, today time.Time, err error) {
	offset, err = r.Offset(ctx, tenantID)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("analytics performance: policy: %w", err)
	}
	return offset, expiry.BusinessDay(r.Now(), offset), nil
}

// window reads the facts of the business days [from, to], with what counting them looks up.
func (r Reads) window(ctx context.Context, tenantID tenancy.ID, offset int, from, to time.Time) ([]activity.Fact, error) {
	facts, err := r.Facts.ListByWindow(ctx, tenantID, expiry.DayStart(from, offset), expiry.DayStart(to.AddDate(0, 0, 1), offset))
	if err != nil {
		return nil, fmt.Errorf("analytics performance: facts: %w", err)
	}
	return facts, nil
}

// days is each member's counts per business day of the period.
func (r Reads) days(ctx context.Context, tenantID tenancy.ID, p reportperiod.Period) (map[string][]activity.Day, error) {
	offset, today, err := r.clock(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	facts, err := r.window(ctx, tenantID, offset, p.From, p.To)
	if err != nil {
		return nil, err
	}
	out := map[string][]activity.Day{}
	for _, d := range activity.Tally(facts, offset, p.From, p.To.AddDate(0, 0, 1), today) {
		out[d.MemberID] = append(out[d.MemberID], d)
	}
	return out, nil
}

// members is the people the scope shows.
func (r Reads) members(ctx context.Context, tenantID tenancy.ID, scope leadscope.Scope) ([]activitytarget.Member, error) {
	all := scope.Unrestricted()
	if !all && scope.MemberCount() == 0 {
		return nil, nil
	}
	people, err := r.People.Members(ctx, tenantID, scope.Members(), all)
	if err != nil {
		return nil, fmt.Errorf("analytics performance: members: %w", err)
	}
	return people, nil
}

func total(days []activity.Day) activity.Counts {
	var c activity.Counts
	for _, d := range days {
		c.Merge(d.Counts)
	}
	return c
}

// NetInvoicedPaise is what was billed less what was credited back.
func NetInvoicedPaise(c activity.Counts) int64 { return c.InvoicedPaise - c.CreditedPaise }

// BucketSize picks the spark's bucket from the period's length.
func BucketSize(p reportperiod.Period) string {
	switch n := int(p.To.Sub(p.From).Hours()/24) + 1; {
	case n <= 62:
		return BucketDay
	case n <= 182:
		return BucketWeek
	}
	return BucketMonth
}

// BucketStarts are the first days of the period's buckets.
func BucketStarts(p reportperiod.Period) []time.Time {
	size := BucketSize(p)
	var out []time.Time
	for d := p.From; !d.After(p.To); {
		out = append(out, d)
		switch size {
		case BucketDay:
			d = d.AddDate(0, 0, 1)
		case BucketWeek:
			d = d.AddDate(0, 0, 7)
		default:
			d = time.Date(d.Year(), d.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		}
	}
	return out
}

// Series adds the days up per bucket.
func Series(p reportperiod.Period, days []activity.Day) []activity.Counts {
	starts := BucketStarts(p)
	out := make([]activity.Counts, len(starts))
	for _, d := range days {
		i, found := slices.BinarySearchFunc(starts, d.Day, time.Time.Compare)
		if !found {
			i--
		}
		if i >= 0 {
			out[i].Merge(d.Counts)
		}
	}
	return out
}

// monthsOf are the first days of the months the period touches.
func monthsOf(p reportperiod.Period) []time.Time {
	var out []time.Time
	for m := time.Date(p.From.Year(), p.From.Month(), 1, 0, 0, 0, 0, time.UTC); !m.After(p.To); m = m.AddDate(0, 1, 0) {
		out = append(out, m)
	}
	return out
}

// GetScorecardsQuery asks for the scorecards of the members in the caller's scope.
type GetScorecardsQuery struct {
	TenantID tenancy.ID
	CallerID string
	Scope    leadscope.Scope
	// Root cuts the tree at one member; empty is the whole scope.
	Root   string
	Period reportperiod.Period
	// Compare is the period to set beside it, if any.
	Compare *reportperiod.Period
}

// Scorecard is one member: their own activity and their team's (their own and everyone under them).
type Scorecard struct {
	MembershipID string
	PersonID     string
	Name         string
	ReportsTo    string
	ManagerName  string
	Depth        int
	Active       bool
	Left         bool
	Own, Team    activity.Counts
	CompareOwn   activity.Counts
	CompareTeam  activity.Counts
	// SalesTargetPaise and Targets are the member's own, over the months the period touches.
	SalesTargetPaise *int64
	Targets          map[string]int64
	AchievedBps      map[string]int64
	Days             []activity.Day
}

func (s Scorecard) quiet() bool {
	var none activity.Counts
	return s.Own == none && s.Team == none && s.CompareOwn == none && s.CompareTeam == none &&
		len(s.Targets) == 0 && s.SalesTargetPaise == nil
}

// Scorecards are the members as a reporting forest in preorder.
type Scorecards struct {
	Basis string
	Nodes []Scorecard
}

// GetScorecardsHandler reads the scorecards.
type GetScorecardsHandler struct{ r Reads }

// NewGetScorecardsHandler wires the handler.
func NewGetScorecardsHandler(r Reads) GetScorecardsHandler { return GetScorecardsHandler{r: r.check()} }

// Handle reads.
func (h GetScorecardsHandler) Handle(ctx context.Context, q GetScorecardsQuery) (Scorecards, error) {
	// policy-reads: targets.basis
	basis, err := h.r.Basis(ctx, q.TenantID)
	if err != nil {
		return Scorecards{}, fmt.Errorf("analytics scorecards: basis: %w", err)
	}
	if basis == "" {
		basis = commercepolicy.TargetsBilled
	}
	out := Scorecards{Basis: basis, Nodes: []Scorecard{}}
	people, err := h.r.members(ctx, q.TenantID, q.Scope)
	if err != nil {
		return Scorecards{}, err
	}
	if len(people) > 0 {
		if out.Nodes, err = h.cards(ctx, q, people); err != nil {
			return Scorecards{}, err
		}
	}
	if q.Root == "" {
		return out, nil
	}
	i := slices.IndexFunc(out.Nodes, func(n Scorecard) bool { return n.MembershipID == q.Root })
	if i < 0 {
		return Scorecards{}, ErrMemberNotFound
	}
	depth, end := out.Nodes[i].Depth, i+1
	for end < len(out.Nodes) && out.Nodes[end].Depth > depth {
		end++
	}
	out.Nodes = out.Nodes[i:end]
	for n := range out.Nodes {
		out.Nodes[n].Depth -= depth
	}
	return out, nil
}

func (h GetScorecardsHandler) cards(ctx context.Context, q GetScorecardsQuery, people []activitytarget.Member) ([]Scorecard, error) {
	days, err := h.r.days(ctx, q.TenantID, q.Period)
	if err != nil {
		return nil, err
	}
	var before map[string][]activity.Day
	if q.Compare != nil {
		if before, err = h.r.days(ctx, q.TenantID, *q.Compare); err != nil {
			return nil, err
		}
	}
	months := monthsOf(q.Period)
	periods := make([]string, len(months))
	for i, m := range months {
		periods[i] = m.Format(activitytarget.PeriodLayout)
	}
	plans, err := h.r.Plans.ListByPeriods(ctx, q.TenantID, periods)
	if err != nil {
		return nil, fmt.Errorf("analytics scorecards: plans: %w", err)
	}
	targets, _ := sumPlans(plans, false)
	sales, err := h.salesTargets(ctx, q, months)
	if err != nil {
		return nil, err
	}

	stubs := make(map[string]*MemberView, len(people))
	byID := make(map[string]*Scorecard, len(people))
	for _, p := range people {
		id := p.MembershipID
		stubs[id] = &MemberView{MembershipID: id, Name: p.Name, ReportsTo: p.ReportsTo}
		c := &Scorecard{
			MembershipID: id, PersonID: p.PersonID, Name: p.Name, ReportsTo: p.ReportsTo,
			Active: p.Active, Left: !p.LeftAt.IsZero(),
			Own: total(days[id]), CompareOwn: total(before[id]), Days: days[id],
			Targets: targets[id], AchievedBps: map[string]int64{},
		}
		if v, ok := sales[id]; ok {
			c.SalesTargetPaise = &v
		}
		c.measure()
		c.Team, c.CompareTeam = c.Own, c.CompareOwn
		byID[id] = c
	}
	order := preorder(stubs, q.CallerID)
	// children follow their manager, so walking backwards rolls every subtree up before its root
	kept, hasKeptChild := map[string]bool{}, map[string]bool{}
	for i := len(order) - 1; i >= 0; i-- {
		c := byID[order[i].MembershipID]
		c.Depth = order[i].Depth
		var parent *Scorecard
		if c.Depth > 0 {
			parent = byID[c.ReportsTo]
			parent.Team.Merge(c.Team)
			parent.CompareTeam.Merge(c.CompareTeam)
			c.ManagerName = parent.Name
		}
		// A leaver stays while the period holds something of theirs or of someone under them.
		if c.Active || !c.quiet() || hasKeptChild[c.MembershipID] || c.MembershipID == q.Root {
			kept[c.MembershipID] = true
			if parent != nil {
				hasKeptChild[parent.MembershipID] = true
			}
		}
	}
	out := make([]Scorecard, 0, len(order))
	for _, o := range order {
		if kept[o.MembershipID] {
			out = append(out, *byID[o.MembershipID])
		}
	}
	return out, nil
}

// salesTargets sums each member's money targets over the months.
func (h GetScorecardsHandler) salesTargets(ctx context.Context, q GetScorecardsQuery, months []time.Time) (map[string]int64, error) {
	sales := map[string]int64{}
	// shortcut: a period that starts or ends inside a month takes that month's whole target, prorate if asked.
	for chunk := range slices.Chunk(months, salesTargetChunk) {
		got, err := h.r.SalesTargets(ctx, q.TenantID, q.Scope, chunk[0], chunk[len(chunk)-1])
		if err != nil {
			return nil, fmt.Errorf("analytics scorecards: sales targets: %w", err)
		}
		for id, v := range got {
			sales[id] += v
		}
	}
	return sales, nil
}

// measure fills each set target's achieved share, in basis points.
func (s *Scorecard) measure() {
	if s.Targets == nil {
		s.Targets = map[string]int64{}
	}
	achieved := achievedOf(s.Own)
	for metric, target := range s.Targets {
		if target > 0 {
			s.AchievedBps[metric] = achieved[metric] * 10_000 / target
		}
	}
}

// GetMemberScorecardQuery drills into one member; a member outside the scope is not found.
type GetMemberScorecardQuery struct {
	TenantID     tenancy.ID
	CallerID     string
	Scope        leadscope.Scope
	MembershipID string
	Period       reportperiod.Period
	Compare      *reportperiod.Period
}

// MemberScorecard is one member's card, their series and what is overdue now.
type MemberScorecard struct {
	Basis string
	Scorecard
	OpenOverdueFollowUps int64
}

// GetMemberScorecardHandler reads one member.
type GetMemberScorecardHandler struct{ cards GetScorecardsHandler }

// NewGetMemberScorecardHandler wires the handler.
func NewGetMemberScorecardHandler(r Reads) GetMemberScorecardHandler {
	return GetMemberScorecardHandler{cards: NewGetScorecardsHandler(r)}
}

// Handle reads.
func (h GetMemberScorecardHandler) Handle(ctx context.Context, q GetMemberScorecardQuery) (MemberScorecard, error) {
	if !q.Scope.Allows(q.MembershipID) {
		return MemberScorecard{}, ErrMemberNotFound
	}
	// the same read as the list, so a drill never disagrees with its row
	got, err := h.cards.Handle(ctx, GetScorecardsQuery{
		TenantID: q.TenantID, CallerID: q.CallerID, Scope: q.Scope, Root: q.MembershipID, Period: q.Period, Compare: q.Compare,
	})
	if err != nil {
		return MemberScorecard{}, err
	}
	overdue, err := h.cards.r.Facts.CountOpenOverdue(ctx, q.TenantID, []string{q.MembershipID}, h.cards.r.Now())
	if err != nil {
		return MemberScorecard{}, fmt.Errorf("analytics scorecard: overdue: %w", err)
	}
	return MemberScorecard{Basis: got.Basis, Scorecard: got.Nodes[0], OpenOverdueFollowUps: overdue[q.MembershipID]}, nil
}
