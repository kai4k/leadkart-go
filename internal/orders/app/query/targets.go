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
}

// TargetsView is the targets board of a range.
type TargetsView struct {
	Basis string
	From  string
	To    string
	AsOf  time.Time
	Nodes []TargetNodeView
}

// GetTargetsQuery asks the board for a range of months, inside the caller's scope.
type GetTargetsQuery struct {
	TenantID   tenant.ID
	CallerID   string
	Scope      leadscope.Scope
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
		now = time.Now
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

// parsePeriodRange validates a from..to month range.
func parsePeriodRange(from, to string) (targetplan.Period, targetplan.Period, error) {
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
	from, to, err := parsePeriodRange(q.From, q.To)
	if err != nil {
		return TargetsView{}, err
	}
	pol, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return TargetsView{}, fmt.Errorf("orders targets: policy: %w", err)
	}
	offset := pol.Policy.Expiry.BusinessDayUTCOffsetMinutes
	basis := pol.Policy.Targets.Basis
	start, end := monthBounds(from, to, offset)
	tid := tenancy.ID(q.TenantID.String())

	all := q.Scope.Unrestricted() && !q.OnlyCaller
	members := q.Scope.Members()
	if q.OnlyCaller {
		members = []string{q.CallerID}
	}
	if !all && len(members) == 0 {
		return TargetsView{Basis: basis, From: q.From, To: q.To, AsOf: h.now().UTC(), Nodes: []TargetNodeView{}}, nil
	}
	people, err := h.people.Members(ctx, q.TenantID, members, all)
	if err != nil {
		return TargetsView{}, fmt.Errorf("orders targets: members: %w", err)
	}
	data, err := h.reader.Board(ctx, tid, BoardRequest{
		Basis: basis, PeriodFrom: from.String(), PeriodTo: to.String(), From: start, To: end, Members: members, All: all,
	})
	if err != nil {
		return TargetsView{}, err
	}
	names, err := h.productNames(ctx, q.TenantID, data.Lines)
	if err != nil {
		return TargetsView{}, err
	}
	nodes := buildTargetTree(people, data, names, q.CallerID, from == to)
	return TargetsView{Basis: basis, From: q.From, To: q.To, AsOf: h.now().UTC(), Nodes: nodes}, nil
}

func (h GetTargetsHandler) productNames(ctx context.Context, tenantID tenant.ID, lines []PlanLineRow) (map[string]string, error) {
	var ids []string
	for _, l := range lines {
		if !slices.Contains(ids, l.ProductID) {
			ids = append(ids, l.ProductID)
		}
	}
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	names, err := h.products.ProductNames(ctx, tenantID, ids)
	if err != nil {
		return nil, fmt.Errorf("orders targets: product names: %w", err)
	}
	return names, nil
}

// buildTargetTree lays the members out as a forest in preorder (the caller's own tree first,
// then by name) and rolls each subtree up. A leaver with no target and nothing achieved is left
// out; one with either stays, so a manager's roll-up still adds up.
func buildTargetTree(people []targetplan.Member, data BoardData, names map[string]string, caller string, singleMonth bool) []TargetNodeView {
	byID := make(map[string]*TargetNodeView, len(people))
	order := make([]string, 0, len(people))
	for _, p := range people {
		byID[p.MembershipID] = &TargetNodeView{
			MembershipID: p.MembershipID, PersonID: p.PersonID, Name: p.Name, Active: p.Active, ReportsTo: p.ReportsTo,
			AchievedPaise: data.Achieved[p.MembershipID],
		}
		order = append(order, p.MembershipID)
	}
	for _, pl := range data.Plans {
		n := byID[pl.MembershipID]
		if n == nil {
			continue
		}
		if pl.ValuePaise != nil {
			sum := *pl.ValuePaise
			if n.TargetPaise != nil {
				sum += *n.TargetPaise
			}
			n.TargetPaise = &sum
		}
		if singleMonth {
			n.Version = pl.Version
		}
	}
	attachTargetProducts(byID, data, names)
	return layoutTargetTree(byID, order, caller)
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
// rolls each subtree up.
func layoutTargetTree(byID map[string]*TargetNodeView, order []string, caller string) []TargetNodeView {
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
		keep := n.Active || n.TargetPaise != nil || n.AchievedPaise != 0 || len(n.Products) > 0
		kids := slices.Clone(children[id])
		byName(kids)
		for _, c := range kids {
			ct, ca, ck := walk(c, depth+1)
			if ct != nil {
				v := *ct
				if team != nil {
					v += *team
				}
				team = &v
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
		if n.Depth >= 0 { // the idle leavers are marked -1
			kept = append(kept, n)
		}
	}
	return kept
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
	CallerID string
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
	var pids, who []string
	for _, r := range rows {
		for _, l := range r.Lines {
			pids = append(pids, l.ProductID)
		}
		if r.ChangedBy != "" {
			who = append(who, r.ChangedBy)
		}
	}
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
