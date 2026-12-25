package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The leaderboard's metrics.
const (
	BoardSales       = "sales"
	BoardCollections = "collections"
	BoardConversions = "conversions"
	BoardCalls       = "calls"
)

// ErrInvalidMetric is a leaderboard metric there is no board for.
var ErrInvalidMetric = errors.New("analytics leaderboard: invalid metric")

// GetLeaderboardQuery asks to rank the members of a scope: the whole company for the company board,
// the caller's tree for the team board.
type GetLeaderboardQuery struct {
	TenantID tenancy.ID
	CallerID string
	Scope    leadscope.Scope
	Metric   string
	Period   reportperiod.Period
	Limit    int
	// Names lists the ranking; without it the caller sees only their own place.
	Names bool
}

// LeaderboardEntry is one place. Ties share a rank.
type LeaderboardEntry struct {
	Rank         int
	MembershipID string
	Name         string
	Value        int64
}

// Leaderboard is the top of the ranking and the caller's own place, Me nil when they are not in it.
type Leaderboard struct {
	Basis   string
	Entries []LeaderboardEntry
	Me      *LeaderboardEntry
	Of      int
}

// GetLeaderboardHandler ranks.
type GetLeaderboardHandler struct{ r Reads }

// NewGetLeaderboardHandler wires the handler.
func NewGetLeaderboardHandler(r Reads) GetLeaderboardHandler {
	return GetLeaderboardHandler{r: r.check()}
}

func boardValue(metric, basis string, c activity.Counts) int64 {
	switch metric {
	case BoardSales:
		if basis == commercepolicy.TargetsBooked {
			return c.OrdersPaise
		}
		return NetInvoicedPaise(c)
	case BoardCollections:
		return c.CollectionsPaise
	case BoardConversions:
		return c.Conversions
	}
	return c.Calls
}

// Handle ranks the active sellers of the scope, and anyone else with something to count.
func (h GetLeaderboardHandler) Handle(ctx context.Context, q GetLeaderboardQuery) (Leaderboard, error) {
	if !slices.Contains([]string{BoardSales, BoardCollections, BoardConversions, BoardCalls}, q.Metric) {
		return Leaderboard{}, ErrInvalidMetric
	}
	// policy-reads: targets.basis
	basis, err := h.r.Basis(ctx, q.TenantID)
	if err != nil {
		return Leaderboard{}, fmt.Errorf("analytics leaderboard: basis: %w", err)
	}
	out := Leaderboard{Basis: basis, Entries: []LeaderboardEntry{}}
	people, err := h.r.members(ctx, q.TenantID, q.Scope)
	if err != nil || len(people) == 0 {
		return out, err
	}
	var active []string
	for _, p := range people {
		if p.Active {
			active = append(active, p.MembershipID)
		}
	}
	sellers, err := h.r.Sellers(ctx, q.TenantID, active)
	if err != nil {
		return Leaderboard{}, fmt.Errorf("analytics leaderboard: sellers: %w", err)
	}
	days, err := h.r.days(ctx, q.TenantID, q.Period)
	if err != nil {
		return Leaderboard{}, err
	}
	var all []LeaderboardEntry
	for _, p := range people {
		v := boardValue(q.Metric, basis, total(days[p.MembershipID]))
		if v != 0 || sellers[p.MembershipID] {
			all = append(all, LeaderboardEntry{MembershipID: p.MembershipID, Name: p.Name, Value: v})
		}
	}
	slices.SortFunc(all, func(a, b LeaderboardEntry) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.MembershipID, b.MembershipID))
	})
	out.Of = len(all)
	for i := range all {
		all[i].Rank = i + 1
		if i > 0 && all[i].Value == all[i-1].Value {
			all[i].Rank = all[i-1].Rank
		}
		if all[i].MembershipID == q.CallerID {
			me := all[i]
			out.Me = &me
		}
	}
	if q.Names {
		out.Entries = append(out.Entries, all[:min(q.Limit, len(all))]...)
	}
	return out, nil
}
