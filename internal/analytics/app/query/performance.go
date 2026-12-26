package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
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

// SalesTarget is a member's money target and their team's (their own included); nil when none is set.
type SalesTarget struct{ Own, Team *int64 }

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
	// SalesTargets are the sales targets of the scope's members over the months from..to (at most 12),
	// rolled up the reporting tree by their owner.
	SalesTargets func(ctx context.Context, tenantID tenancy.ID, scope leadscope.Scope, from, to time.Time) (map[string]SalesTarget, error)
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

// SalesPaise is the sales the company's targets basis counts: orders booked, or billed less credited.
func SalesPaise(basis string, c activity.Counts) int64 {
	if basis == commercepolicy.TargetsBooked {
		return c.OrdersPaise
	}
	return NetInvoicedPaise(c)
}

// basis is the company's targets basis, billed when it has set none.
func (r Reads) basis(ctx context.Context, tenantID tenancy.ID) (string, error) {
	// policy-reads: targets.basis
	basis, err := r.Basis(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("analytics performance: basis: %w", err)
	}
	if basis == "" {
		return commercepolicy.TargetsBilled, nil
	}
	return basis, nil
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

// likeForLike is against as far as current has run: a period still running is never set against the
// whole of the other. Spans that start whole months apart stop on the same day, others after as many days.
func likeForLike(current, against reportperiod.Period, today time.Time) reportperiod.Period {
	if !current.To.After(today) {
		return against
	}
	back := (current.From.Year()-against.From.Year())*12 + int(current.From.Month()-against.From.Month())
	end := against.From.AddDate(0, 0, int(today.Sub(current.From)/(24*time.Hour)))
	if current.From.AddDate(0, -back, 0).Equal(against.From) {
		end = sameDay(today, back)
	}
	if end.Before(against.To) {
		against.To = end
	}
	return against
}

// monthlyTargetsApply says whether the targets of the period's months measure the period: it starts
// with a month, and ends with one or today.
func monthlyTargetsApply(p reportperiod.Period, today time.Time) bool {
	return p.From.Day() == 1 && (p.To.AddDate(0, 0, 1).Day() == 1 || p.To.Equal(today))
}

// Performance is what was sold and done against the targets set for the period's months.
type Performance struct {
	SalesPaise       int64
	SalesTargetPaise *int64
	SalesAchievedBps *int64
	// Targets are the set ones; Achieved and AchievedBps answer the same metrics.
	Targets, Achieved, AchievedBps map[string]int64
	// Trend is the sales of each bucket.
	Trend []int64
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
	// Team targets are the sum of those set in the subtree; its achieved figures are the whole subtree's.
	OwnPerformance, TeamPerformance Performance
	Days                            []activity.Day
}

func (s Scorecard) quiet() bool {
	var none activity.Counts
	return s.Own == none && s.Team == none && s.CompareOwn == none && s.CompareTeam == none &&
		len(s.OwnPerformance.Targets) == 0 && s.OwnPerformance.SalesTargetPaise == nil
}

// Frame is what the figures of scorecards are counted over and measured by.
type Frame struct {
	Basis string
	// Through is the last day counted of a period still running, else zero.
	Through time.Time
	// ComparePeriod is the days the compare figures count; nil when nothing is compared.
	ComparePeriod *reportperiod.Period
	// HasTargets says the period's months measure it; without it there are no targets or percentages.
	HasTargets bool
}

// Scorecards are the members as a reporting forest in preorder.
type Scorecards struct {
	Frame
	Nodes []Scorecard
}

// GetScorecardsHandler reads the scorecards.
type GetScorecardsHandler struct{ r Reads }

// NewGetScorecardsHandler wires the handler.
func NewGetScorecardsHandler(r Reads) GetScorecardsHandler { return GetScorecardsHandler{r: r.check()} }

// Handle reads.
func (h GetScorecardsHandler) Handle(ctx context.Context, q GetScorecardsQuery) (Scorecards, error) {
	basis, err := h.r.basis(ctx, q.TenantID)
	if err != nil {
		return Scorecards{}, err
	}
	_, today, err := h.r.clock(ctx, q.TenantID)
	if err != nil {
		return Scorecards{}, err
	}
	out := Scorecards{Frame: Frame{Basis: basis, HasTargets: monthlyTargetsApply(q.Period, today)}, Nodes: []Scorecard{}}
	// a running period is counted through today, so a follow-up due later is not yet one of its own;
	// a period that has not begun is counted whole
	counted := q.Period
	begun := !q.Period.From.After(today)
	if begun && q.Period.To.After(today) {
		counted.To, out.Through = today, today
	}
	if q.Compare != nil && begun {
		against := likeForLike(q.Period, *q.Compare, today)
		out.ComparePeriod = &against
	}
	people, err := h.r.members(ctx, q.TenantID, q.Scope)
	if err != nil {
		return Scorecards{}, err
	}
	if len(people) > 0 {
		if out.Nodes, err = h.cards(ctx, q, out.Frame, counted, people); err != nil {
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

func (h GetScorecardsHandler) cards(
	ctx context.Context, q GetScorecardsQuery, frame Frame, counted reportperiod.Period, people []activitytarget.Member,
) ([]Scorecard, error) {
	basis := frame.Basis
	days, err := h.r.days(ctx, q.TenantID, counted)
	if err != nil {
		return nil, err
	}
	var before map[string][]activity.Day
	if frame.ComparePeriod != nil {
		if before, err = h.r.days(ctx, q.TenantID, *frame.ComparePeriod); err != nil {
			return nil, err
		}
	}
	var targets map[string]map[string]int64
	var sales map[string]SalesTarget
	if frame.HasTargets {
		if targets, sales, err = h.targets(ctx, q); err != nil {
			return nil, err
		}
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
		}
		own := &c.OwnPerformance
		own.Targets = maps.Clone(targets[id])
		if own.Targets == nil {
			own.Targets = map[string]int64{}
		}
		own.SalesTargetPaise = sales[id].Own
		for _, b := range Series(q.Period, days[id]) {
			own.Trend = append(own.Trend, SalesPaise(basis, b))
		}
		c.Team, c.CompareTeam = c.Own, c.CompareOwn
		c.TeamPerformance = Performance{Targets: maps.Clone(own.Targets), SalesTargetPaise: sales[id].Team, Trend: slices.Clone(own.Trend)}
		byID[id] = c
	}
	order := preorder(stubs, q.CallerID)
	// children follow their manager, so walking backwards rolls every subtree up before its root
	kept, hasKeptChild := map[string]bool{}, map[string]bool{}
	for i := len(order) - 1; i >= 0; i-- {
		c := byID[order[i].MembershipID]
		c.Depth = order[i].Depth
		// every report has been added by now
		c.OwnPerformance.measure(basis, c.Own)
		c.TeamPerformance.measure(basis, c.Team)
		var parent *Scorecard
		if c.Depth > 0 {
			parent = byID[c.ReportsTo]
			parent.Team.Merge(c.Team)
			parent.CompareTeam.Merge(c.CompareTeam)
			parent.TeamPerformance.add(c.TeamPerformance)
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

// targets reads what was set for the period's months: activity targets per member, and their owner's
// sales targets.
func (h GetScorecardsHandler) targets(ctx context.Context, q GetScorecardsQuery) (map[string]map[string]int64, map[string]SalesTarget, error) {
	months := monthsOf(q.Period)
	periods := make([]string, len(months))
	for i, m := range months {
		periods[i] = m.Format(activitytarget.PeriodLayout)
	}
	plans, err := h.r.Plans.ListByPeriods(ctx, q.TenantID, periods)
	if err != nil {
		return nil, nil, fmt.Errorf("analytics scorecards: plans: %w", err)
	}
	set, _ := sumPlans(plans, false)
	sales := map[string]SalesTarget{}
	for chunk := range slices.Chunk(months, salesTargetChunk) {
		got, err := h.r.SalesTargets(ctx, q.TenantID, q.Scope, chunk[0], chunk[len(chunk)-1])
		if err != nil {
			return nil, nil, fmt.Errorf("analytics scorecards: sales targets: %w", err)
		}
		for id, v := range got {
			sum := sales[id]
			sales[id] = SalesTarget{Own: addPaise(sum.Own, v.Own), Team: addPaise(sum.Team, v.Team)}
		}
	}
	return set, sales, nil
}

// addPaise adds two targets, nil being none set.
func addPaise(a, b *int64) *int64 {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	sum := *a + *b
	return &sum
}

// add rolls a report's team up into its manager's; the sales target arrives already rolled up.
func (p *Performance) add(q Performance) {
	for metric, v := range q.Targets {
		p.Targets[metric] += v
	}
	for i, v := range q.Trend {
		p.Trend[i] += v
	}
}

// measure fills the sales and what each set target has achieved of c.
func (p *Performance) measure(basis string, c activity.Counts) {
	p.SalesPaise = SalesPaise(basis, c)
	if t := p.SalesTargetPaise; t != nil && *t > 0 {
		bps := p.SalesPaise * 10_000 / *t
		p.SalesAchievedBps = &bps
	}
	p.Achieved, p.AchievedBps = map[string]int64{}, map[string]int64{}
	done := achievedOf(c)
	for metric, target := range p.Targets {
		p.Achieved[metric] = done[metric]
		if target > 0 {
			p.AchievedBps[metric] = done[metric] * 10_000 / target
		}
	}
}

// TargetMonths are the first and last months whose targets a period's figures are set against.
func TargetMonths(p reportperiod.Period) (first, last time.Time) {
	months := monthsOf(p)
	return months[0], months[len(months)-1]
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
	Frame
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
	return MemberScorecard{Frame: got.Frame, Scorecard: got.Nodes[0], OpenOverdueFollowUps: overdue[q.MembershipID]}, nil
}
