package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// ErrInvalidPeriod is a period range that is not YYYY-MM to YYYY-MM, in order, within a year.
var ErrInvalidPeriod = errors.New("orders targets: invalid period")

// ErrTargetHistoryNotFound is a member-month the caller may not see or that has no plan.
var ErrTargetHistoryNotFound = errors.New("orders targets: history not found")

// maxTargetMonths is the longest range one read covers (a financial year).
const maxTargetMonths = 12

// TargetProductView is one product line of a node: the boxes asked and the boxes sold.
type TargetProductView struct {
	ProductID string
	Name      string
	TargetQty int64
	SoldQty   int64
}

// TargetNodeView is one member of the targets tree.
type TargetNodeView struct {
	MembershipID string
	PersonID     string
	Name         string
	Active       bool
	ReportsTo    string
	Depth        int
	// TargetPaise is the member's own target over the range; nil when none is set.
	TargetPaise   *int64
	AchievedPaise int64
	// TeamTargetPaise and TeamAchievedPaise add the member's subtree (the member included).
	TeamTargetPaise   *int64
	TeamAchievedPaise int64
	// Version is the plan's version when the range is one month; 0 otherwise or when no plan.
	Version  int
	Products []TargetProductView
	// CanSet reports whether the caller may set this member's target (their reach covers the
	// member, who sells or already has a plan); never the caller's own node.
	CanSet bool
}

// TargetsView is the targets board of a range.
type TargetsView struct {
	Basis string
	From  string
	To    string
	AsOf  time.Time
	// CurrentPeriod and CurrentDay are the company's business month and day of month at AsOf
	// (its business-day offset): what "this month", the quarter and the days left run on.
	CurrentPeriod string
	CurrentDay    int
	Nodes         []TargetNodeView
}

// GetTargetsQuery asks the board for a range of months, inside the caller's scope. An empty
// From and To is the company's current business month.
type GetTargetsQuery struct {
	TenantID   tenant.ID
	CallerID   string
	Scope      leadscope.Scope
	Reach      leadscope.Reach
	From, To   string
	OnlyCaller bool
}

// GetTargetsHandler composes the targets board: the caller's scope members as a tree, with
// each member's target, what they achieved and the roll-up of their subtree.
type GetTargetsHandler struct {
	reader   TargetReader
	people   targetplan.MemberLister
	products targetplan.Products
	policy   PolicyReader
	now      func() time.Time
}

// NewGetTargetsHandler wires the handler.
func NewGetTargetsHandler(reader TargetReader, people targetplan.MemberLister, products targetplan.Products, policy PolicyReader, now func() time.Time) GetTargetsHandler {
	if reader == nil || people == nil || products == nil || policy == nil {
		panic("query: NewGetTargetsHandler reader, people, products and policy required")
	}
	if now == nil {
		panic("NewGetTargetsHandler requires a clock")
	}
	return GetTargetsHandler{reader: reader, people: people, products: products, policy: policy, now: now}
}

// monthBounds is the instants [start of from, start of the month after to) at the company's
// business-day offset.
func monthBounds(from, to targetplan.Period, offsetMinutes int) (time.Time, time.Time) {
	return expiry.DayStart(from.Start(), offsetMinutes), expiry.DayStart(to.Next().Start(), offsetMinutes)
}

func monthsBetween(from, to targetplan.Period) int {
	f, t := from.Start(), to.Start()
	return (t.Year()-f.Year())*12 + int(t.Month()) - int(f.Month()) + 1
}

// parsePeriodRange validates a from..to month range; both empty is the current month.
func parsePeriodRange(from, to string, current targetplan.Period) (targetplan.Period, targetplan.Period, error) {
	if from == "" && to == "" {
		return current, current, nil
	}
	f, err := targetplan.ParsePeriod(from)
	if err != nil {
		return "", "", ErrInvalidPeriod
	}
	t, err := targetplan.ParsePeriod(to)
	if err != nil {
		return "", "", ErrInvalidPeriod
	}
	if n := monthsBetween(f, t); n < 1 || n > maxTargetMonths {
		return "", "", ErrInvalidPeriod
	}
	return f, t, nil
}

// Handle reads the board.
func (h GetTargetsHandler) Handle(ctx context.Context, q GetTargetsQuery) (TargetsView, error) {
	pol, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return TargetsView{}, fmt.Errorf("orders targets: policy: %w", err)
	}
	offset := pol.Policy.Expiry.BusinessDayUTCOffsetMinutes
	asOf := h.now().UTC()
	today := expiry.BusinessDay(asOf, offset)
	from, to, err := parsePeriodRange(q.From, q.To, targetplan.PeriodOf(today))
	if err != nil {
		return TargetsView{}, err
	}
	// policy-reads: targets.basis
	view := TargetsView{
		Basis: pol.Policy.Targets.Basis, From: from.String(), To: to.String(), AsOf: asOf,
		CurrentPeriod: targetplan.PeriodOf(today).String(), CurrentDay: today.Day(), Nodes: []TargetNodeView{},
	}
	start, end := monthBounds(from, to, offset)
	tid := tenancy.ID(q.TenantID.String())

	all := q.Scope.Unrestricted() && !q.OnlyCaller
	members := q.Scope.Members()
	if q.OnlyCaller {
		members = []string{q.CallerID}
	}
	if !all && len(members) == 0 {
		return view, nil
	}
	people, err := h.people.Members(ctx, q.TenantID, members, all)
	if err != nil {
		return TargetsView{}, fmt.Errorf("orders targets: members: %w", err)
	}
	sellers, err := h.people.Sellers(ctx, q.TenantID, activeIDs(people))
	if err != nil {
		return TargetsView{}, fmt.Errorf("orders targets: sellers: %w", err)
	}
	data, err := h.reader.Board(ctx, tid, BoardRequest{
		Basis: view.Basis, PeriodFrom: from.String(), PeriodTo: to.String(), From: start, To: end, Members: members, All: all,
	})
	if err != nil {
		return TargetsView{}, err
	}
	names, err := h.productNames(ctx, q.TenantID, data.Lines)
	if err != nil {
		return TargetsView{}, err
	}
	view.Nodes = buildTargetTree(targetTree{
		people: people, sellers: sellers, data: data, names: names, caller: q.CallerID, reach: q.Reach, singleMonth: from == to,
	})
	return view, nil
}

func activeIDs(people []targetplan.Member) []string {
	out := make([]string, 0, len(people))
	for _, p := range people {
		if p.Active {
			out = append(out, p.MembershipID)
		}
	}
	return out
}

func (h GetTargetsHandler) productNames(ctx context.Context, tenantID tenant.ID, lines []PlanLineRow) (map[string]string, error) {
	pids := ids.Distinct(func(yield func(string) bool) {
		for _, l := range lines {
			if !yield(l.ProductID) {
				return
			}
		}
	})
	if len(pids) == 0 {
		return map[string]string{}, nil
	}
	names, err := h.products.ProductNames(ctx, tenantID, pids)
	if err != nil {
		return nil, fmt.Errorf("orders targets: product names: %w", err)
	}
	return names, nil
}

// targetTree is what one board's tree is built from.
type targetTree struct {
	people      []targetplan.Member
	sellers     map[string]bool
	data        BoardData
	names       map[string]string
	caller      string
	reach       leadscope.Reach
	singleMonth bool
}

// buildTargetTree lays the members out as a forest in preorder (the caller's own tree first,
// then by name) and rolls each subtree up. The tree holds the people a target is for: the
// active members who sell ([targetplan.MemberLister.Sellers]), anyone with a target or sales in
// the range (a leaver's numbers stay in their manager's roll-up), the caller, and the managers
// above them; a dispatch packer or an accountant with none of those is left out.
func buildTargetTree(t targetTree) []TargetNodeView {
	byID := make(map[string]*TargetNodeView, len(t.people))
	ranks := make(map[string]int, len(t.people))
	order := make([]string, 0, len(t.people))
	for _, p := range t.people {
		byID[p.MembershipID] = &TargetNodeView{
			MembershipID: p.MembershipID, PersonID: p.PersonID, Name: p.Name, Active: p.Active, ReportsTo: p.ReportsTo,
			AchievedPaise: t.data.Achieved[p.MembershipID],
		}
		ranks[p.MembershipID] = p.Rank
		order = append(order, p.MembershipID)
	}
	for _, pl := range t.data.Plans {
		n := byID[pl.MembershipID]
		if n == nil {
			continue
		}
		if pl.ValuePaise != nil {
			n.TargetPaise = addPaise(n.TargetPaise, *pl.ValuePaise)
		}
		if t.singleMonth {
			n.Version = pl.Version
		}
	}
	attachTargetProducts(byID, t.data, t.names)
	inPopulation := func(n *TargetNodeView) bool {
		return (n.Active && t.sellers[n.MembershipID]) || n.TargetPaise != nil || n.AchievedPaise != 0 || len(n.Products) > 0 || n.Version > 0
	}
	for id, n := range byID {
		n.CanSet = inPopulation(n) && t.reach.Covers(id, ranks[id])
	}
	return layoutTargetTree(byID, order, t.caller, func(n *TargetNodeView) bool {
		return inPopulation(n) || n.MembershipID == t.caller
	})
}

func addPaise(sum *int64, v int64) *int64 {
	if sum != nil {
		v += *sum
	}
	return &v
}

// attachTargetProducts puts each member's product lines (summed over the months) on their node,
// with the boxes sold beside them.
func attachTargetProducts(byID map[string]*TargetNodeView, data BoardData, names map[string]string) {
	lineQty := map[string]map[string]int64{}
	for _, l := range data.Lines {
		if lineQty[l.MembershipID] == nil {
			lineQty[l.MembershipID] = map[string]int64{}
		}
		lineQty[l.MembershipID][l.ProductID] += l.Quantity
	}
	sold := map[string]map[string]int64{}
	for _, s := range data.Products {
		if sold[s.MembershipID] == nil {
			sold[s.MembershipID] = map[string]int64{}
		}
		sold[s.MembershipID][s.ProductID] += s.Quantity
	}
	for m, lines := range lineQty {
		n := byID[m]
		if n == nil {
			continue
		}
		for pid, qty := range lines {
			n.Products = append(n.Products, TargetProductView{ProductID: pid, Name: names[pid], TargetQty: qty, SoldQty: sold[m][pid]})
		}
		slices.SortFunc(n.Products, func(a, b TargetProductView) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ProductID, b.ProductID))
		})
	}
}

// layoutTargetTree orders the nodes as a forest in preorder, the caller's own tree first, and
// rolls each subtree up. A node is kept when keep says so or a node under it is kept.
func layoutTargetTree(byID map[string]*TargetNodeView, order []string, caller string, keepNode func(*TargetNodeView) bool) []TargetNodeView {
	children := map[string][]string{}
	var roots []string
	for _, id := range order {
		n := byID[id]
		if parent, ok := byID[n.ReportsTo]; ok && n.ReportsTo != id && parent != nil {
			children[n.ReportsTo] = append(children[n.ReportsTo], id)
		} else {
			roots = append(roots, id)
		}
	}
	byName := func(ids []string) {
		slices.SortFunc(ids, func(a, b string) int {
			return cmp.Or(strings.Compare(strings.ToLower(byID[a].Name), strings.ToLower(byID[b].Name)), strings.Compare(a, b))
		})
	}
	byName(roots)
	if i := slices.Index(roots, caller); i > 0 {
		roots = slices.Concat([]string{caller}, roots[:i], roots[i+1:])
	}
	out := make([]TargetNodeView, 0, len(order))
	visited := map[string]bool{}
	var walk func(id string, depth int) (target *int64, achieved int64, keep bool)
	walk = func(id string, depth int) (*int64, int64, bool) {
		n := byID[id]
		if visited[id] {
			return nil, 0, false
		}
		visited[id] = true
		n.Depth = depth
		at := len(out)
		out = append(out, TargetNodeView{}) // placeholder: the node's roll-up is known after its children
		team := n.TargetPaise
		teamAchieved := n.AchievedPaise
		keep := keepNode(n)
		kids := slices.Clone(children[id])
		byName(kids)
		for _, c := range kids {
			ct, ca, ck := walk(c, depth+1)
			if ct != nil {
				team = addPaise(team, *ct)
			}
			teamAchieved += ca
			keep = keep || ck
		}
		n.TeamTargetPaise = team
		n.TeamAchievedPaise = teamAchieved
		out[at] = *n
		if !keep {
			out[at].Depth = -1 // dropped below
		}
		return team, teamAchieved, keep
	}
	for _, r := range roots {
		walk(r, 0)
	}
	kept := make([]TargetNodeView, 0, len(out))
	for _, n := range out {
		if n.Depth >= 0 { // the nodes left out are marked -1
			kept = append(kept, n)
		}
	}
	return kept
}

// CountTargetsToSetQuery asks how many members still need a target for a month from the caller.
type CountTargetsToSetQuery struct {
	TenantID tenant.ID
	Reach    leadscope.Reach
	Period   string
}

// CountTargetsToSetHandler counts the members a caller may set a target for who sell, are
// active and have no target for the month (a plan with a value or product lines): the Home's
// "targets to set" row. Exact over the same people the board shows, in a fixed number of reads
// (the members, the sellers among them, the targets set), whatever the company's size.
type CountTargetsToSetHandler struct {
	reader TargetReader
	people targetplan.MemberLister
}

// NewCountTargetsToSetHandler wires the handler.
func NewCountTargetsToSetHandler(reader TargetReader, people targetplan.MemberLister) CountTargetsToSetHandler {
	if reader == nil || people == nil {
		panic("query: NewCountTargetsToSetHandler reader and people required")
	}
	return CountTargetsToSetHandler{reader: reader, people: people}
}

// Handle counts. A reach that covers nobody reads nothing.
func (h CountTargetsToSetHandler) Handle(ctx context.Context, q CountTargetsToSetQuery) (int64, error) {
	period, err := targetplan.ParsePeriod(q.Period)
	if err != nil {
		return 0, ErrInvalidPeriod
	}
	if !q.Reach.Any() {
		return 0, nil
	}
	people, err := h.people.Members(ctx, q.TenantID, q.Reach.Team(), q.Reach.Company())
	if err != nil {
		return 0, fmt.Errorf("orders targets to set: members: %w", err)
	}
	reached := make([]string, 0, len(people))
	for _, p := range people {
		if p.Active && q.Reach.Covers(p.MembershipID, p.Rank) {
			reached = append(reached, p.MembershipID)
		}
	}
	if len(reached) == 0 {
		return 0, nil
	}
	sellers, err := h.people.Sellers(ctx, q.TenantID, reached)
	if err != nil {
		return 0, fmt.Errorf("orders targets to set: sellers: %w", err)
	}
	var selling []string
	for _, id := range reached {
		if sellers[id] {
			selling = append(selling, id)
		}
	}
	if len(selling) == 0 {
		return 0, nil
	}
	set, err := h.reader.SetMembers(ctx, tenancy.ID(q.TenantID.String()), period.String(), selling)
	if err != nil {
		return 0, err
	}
	var n int64
	for _, id := range selling {
		if !set[id] {
			n++
		}
	}
	return n, nil
}

// TargetHistoryView is one member-month's trail.
type TargetHistoryView struct {
	MembershipID string
	Period       string
	Rows         []TargetHistoryRowView
}

// TargetHistoryRowView is one version.
type TargetHistoryRowView struct {
	Version    int
	ValuePaise *int64
	Lines      []TargetProductView
	// ChangedBy is the member who changed it; empty when platform staff did.
	ChangedBy     string
	ChangedByName string
	Reason        string
	ChangedAt     time.Time
}

// GetTargetHistoryQuery asks the trail of one member-month.
type GetTargetHistoryQuery struct {
	TenantID tenant.ID
	Scope    leadscope.Scope
	Member   string
	Period   string
}

// GetTargetHistoryHandler reads a trail for a member inside the caller's scope.
type GetTargetHistoryHandler struct {
	reader   TargetReader
	people   targetplan.MemberLister
	products targetplan.Products
}

// NewGetTargetHistoryHandler wires the handler.
func NewGetTargetHistoryHandler(reader TargetReader, people targetplan.MemberLister, products targetplan.Products) GetTargetHistoryHandler {
	if reader == nil || people == nil || products == nil {
		panic("query: NewGetTargetHistoryHandler reader, people and products required")
	}
	return GetTargetHistoryHandler{reader: reader, people: people, products: products}
}

// Handle reads the trail; a member outside the caller's scope is [ErrTargetHistoryNotFound].
func (h GetTargetHistoryHandler) Handle(ctx context.Context, q GetTargetHistoryQuery) (TargetHistoryView, error) {
	period, err := targetplan.ParsePeriod(q.Period)
	if err != nil {
		return TargetHistoryView{}, ErrInvalidPeriod
	}
	if !q.Scope.Allows(q.Member) {
		return TargetHistoryView{}, ErrTargetHistoryNotFound
	}
	tid := tenancy.ID(q.TenantID.String())
	rows, err := h.reader.History(ctx, tid, q.Member, period.String())
	if err != nil {
		return TargetHistoryView{}, err
	}
	if len(rows) == 0 {
		return TargetHistoryView{}, ErrTargetHistoryNotFound
	}
	// every product and changer once, however many versions name them
	pids := ids.Distinct(func(yield func(string) bool) {
		for _, r := range rows {
			for _, l := range r.Lines {
				if !yield(l.ProductID) {
					return
				}
			}
		}
	})
	who := ids.Distinct(func(yield func(string) bool) {
		for _, r := range rows {
			if r.ChangedBy != "" && !yield(r.ChangedBy) {
				return
			}
		}
	})
	names := map[string]string{}
	if len(pids) > 0 {
		if names, err = h.products.ProductNames(ctx, q.TenantID, pids); err != nil {
			return TargetHistoryView{}, fmt.Errorf("orders targets: product names: %w", err)
		}
	}
	people := map[string]string{}
	if len(who) > 0 {
		ms, perr := h.people.Members(ctx, q.TenantID, who, false)
		if perr != nil {
			return TargetHistoryView{}, fmt.Errorf("orders targets: members: %w", perr)
		}
		for _, m := range ms {
			people[m.MembershipID] = m.Name
		}
	}
	out := TargetHistoryView{MembershipID: q.Member, Period: period.String(), Rows: make([]TargetHistoryRowView, 0, len(rows))}
	for _, r := range rows {
		row := TargetHistoryRowView{
			Version: r.Version, ValuePaise: r.ValuePaise, ChangedBy: r.ChangedBy, ChangedByName: people[r.ChangedBy],
			Reason: r.Reason, ChangedAt: r.ChangedAt, Lines: make([]TargetProductView, 0, len(r.Lines)),
		}
		for _, l := range r.Lines {
			row.Lines = append(row.Lines, TargetProductView{ProductID: l.ProductID, Name: names[l.ProductID], TargetQty: l.Quantity})
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}
