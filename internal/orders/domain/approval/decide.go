package approval

import (
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// This file is the decide rule's facts (ADR 0076 W10, extended): who is above whom, who holds which
// approving permission, and whose limit covers what. The decide commands and the approval reads (the
// queue, the detail, the Home window) share it, so the queue a decider sees and the decisions they
// may take never disagree. The rule is pure: each handler reads the reporting tree and the company's
// policy through its own ports and hands them to [NewDecisionFacts].

// Caller is who is acting, as the token states it.
type Caller struct {
	MembershipID membership.ID
	// Rank is the token's rank claim (nil = none).
	Rank          *int
	Impersonating bool
	// MayApprove reports whether the caller holds the approving permission of a kind.
	MayApprove func(Kind) bool
}

// Permitted reports whether the caller holds kind's approving permission.
func (c Caller) Permitted(kind Kind) bool { return c.MayApprove != nil && c.MayApprove(kind) }

// SubtreeNeeded reports whether the reporting tree must be read to judge rs for c: the Administrator
// tier is above everyone, and on the caller's own requests the walk cannot change the answer (the
// requester is never a decider of their own request, and may always see it).
func SubtreeNeeded(c Caller, rs ...*Request) bool {
	if !SubtreeNeededForBox(c) {
		return false
	}
	return slices.ContainsFunc(rs, func(r *Request) bool { return r.Requester() != c.MembershipID })
}

// SubtreeNeededForBox reports whether the reporting tree must be read to list the caller's decide box,
// which holds only other members' requests: it is needed unless the caller is in the Administrator tier,
// above everyone.
func SubtreeNeededForBox(c Caller) bool { return !commercepolicy.IsAdminTier(c.Rank) }

// Below is the members below the caller in a reporting tree walk (the ids of the caller and everyone
// under them, any depth): the walk with the caller excluded.
//
// The design's rule is "the decider is an ancestor of the requester in the reports-to chain". A
// requester is in the decider's subtree exactly when the decider is among the requester's ancestors:
// the two walks follow the same reports_to links in opposite directions (pinned against the database
// by TestReportingTreePG_AncestorsAreExactlyTheInverseOfSubtree).
func Below(caller membership.ID, walk []string) []membership.ID {
	out := make([]membership.ID, 0, len(walk))
	for _, id := range walk {
		if id != caller.String() {
			out = append(out, membership.ID(id))
		}
	}
	return out
}

// Limit is the caller's own limit for kind (bps for a discount, paise for a write-off); nil for no
// limit.
func Limit(p commercepolicy.Policy, c Caller, kind Kind) *int64 {
	if kind == KindDiscount {
		// policy-reads: approvals.discount_limit_bps.default approvals.discount_limit_bps.team_lead approvals.discount_limit_bps.manager approvals.discount_limit_bps.senior_manager
		v := int64(p.DiscountLimitBps(c.Rank))
		return &v
	}
	// policy-reads: approvals.write_off_limit_paise.default approvals.write_off_limit_paise.team_lead approvals.write_off_limit_paise.manager approvals.write_off_limit_paise.senior_manager
	w := p.WriteOffLimit(c.Rank)
	if w.Unlimited {
		return nil
	}
	return &w.Paise
}

// DecisionFacts are the rule's facts of one caller, read once per request and applied to many
// requests.
type DecisionFacts struct {
	Caller Caller
	// Subtree is the members below the caller (the decide box's requester bound); nil when the
	// caller is above everyone, or when it was not read because no request in hand needed it.
	Subtree []membership.ID
	Policy  commercepolicy.Policy
	// aboveAll is the Administrator tier; below is Subtree as a set, so a page of requests checks
	// each requester in O(1).
	aboveAll bool
	below    map[membership.ID]struct{}
}

// NewDecisionFacts works the facts out from the company's policy, the caller and the members below
// the caller (nil when the tree was not read: see [SubtreeNeeded]).
func NewDecisionFacts(p commercepolicy.Policy, c Caller, subtree []membership.ID) DecisionFacts {
	f := DecisionFacts{Caller: c, Policy: p}
	if commercepolicy.IsAdminTier(c.Rank) {
		f.aboveAll = true
		return f
	}
	f.Subtree = subtree
	f.below = make(map[membership.ID]struct{}, len(subtree))
	for _, id := range subtree {
		f.below[id] = struct{}{}
	}
	return f
}

// Decider applies the facts to one request.
func (f DecisionFacts) Decider(r *Request) Decider {
	limit := Limit(f.Policy, f.Caller, r.Kind())
	_, below := f.below[r.Requester()]
	return Decider{
		MembershipID:  f.Caller.MembershipID,
		Rank:          f.Caller.Rank,
		Above:         f.aboveAll || below,
		Permitted:     f.Caller.Permitted(r.Kind()),
		LimitCovers:   limit == nil || r.RequestedValue() <= *limit,
		Impersonating: f.Caller.Impersonating,
	}
}

// DecideBox is the filter of the caller's decide box for kind: pending requests of members below
// them, strictly junior, within the caller's limit, never their own. ok is false when the caller
// may decide nothing of the kind (no permission, an impersonation session, or no rank claim).
func (f DecisionFacts) DecideBox(kind Kind) (ListFilter, bool) {
	c := f.Caller
	if !c.Permitted(kind) || c.Impersonating || c.Rank == nil {
		return ListFilter{}, false
	}
	return ListFilter{
		Kind: kind, Caller: c.MembershipID, Requesters: f.Subtree,
		CallerRank: *c.Rank, MaxValue: Limit(f.Policy, c, kind),
	}, true
}

// Candidate is an ACTIVE member who holds a kind's approving permission, with their rank.
type Candidate struct {
	MembershipID membership.ID
	Rank         int
}

// Covers reports whether a member of rank may decide value of kind under the company's limits:
// their tier's limit (the cap for the Administrator tier on a discount, none on a write-off).
func Covers(p commercepolicy.Policy, kind Kind, rank int, value int64) bool {
	limit := Limit(p, Caller{Rank: &rank}, kind)
	return limit == nil || value <= *limit
}

// NearestApprover is the member the notification of a new request goes to (design 2026-11-29
// §4.3): the NEAREST of the requester's ancestors who may decide it (an active holder of the kind's
// permission who strictly outranks the requester and whose limit covers the value), walking up the
// chain; when nobody in the chain may, the Administrator tier, the least senior first (an
// Administrator before the Owner, H5). chain is the requester's ancestors nearest first, already
// narrowed to active holders; admins are the active holders of the Administrator tier, any order.
// Any such member may decide (the rule is not serial); only the nearest is told. ok is false when
// nobody may decide it.
func NearestApprover(p commercepolicy.Policy, kind Kind, value int64, requester membership.ID, requesterRank int, chain, admins []Candidate) (membership.ID, bool) {
	eligible := func(c Candidate) bool {
		return c.MembershipID != requester && c.Rank < requesterRank && Covers(p, kind, c.Rank, value)
	}
	for _, c := range chain {
		if eligible(c) {
			return c.MembershipID, true
		}
	}
	tier := slices.Clone(admins)
	slices.SortFunc(tier, func(a, b Candidate) int {
		if a.Rank != b.Rank {
			return b.Rank - a.Rank // the least senior of the tier first: the Owner last
		}
		return strings.Compare(a.MembershipID.String(), b.MembershipID.String())
	})
	for _, c := range tier {
		if commercepolicy.IsAdminTier(&c.Rank) && eligible(c) {
			return c.MembershipID, true
		}
	}
	return "", false
}
