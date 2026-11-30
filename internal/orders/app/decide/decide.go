// Package decide is the one place the approval decide rule's facts are worked out for a caller
// (ADR 0076 W10, extended): who is above whom, who holds which approving permission, and whose
// limit covers what. The decide commands and the approval reads (the queue, the detail, the Home
// window) share it, so the queue a decider sees and the decisions they may take never disagree
// (the inventory sellability precedent).
package decide

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// PolicyReader reads Orders' replica of the company commerce policy (ADR 0070).
type PolicyReader interface {
	ReadPolicy(ctx context.Context, tenantID tenant.ID) (commercepolicy.Versioned, error)
}

// Caller is who is acting, as the token states it.
type Caller struct {
	MembershipID membership.ID
	// Rank is the token's rank claim (nil = none).
	Rank          *int
	Impersonating bool
	// MayApprove reports whether the caller holds the approving permission of a kind.
	MayApprove func(approval.Kind) bool
}

// Permitted reports whether the caller holds kind's approving permission.
func (c Caller) Permitted(kind approval.Kind) bool { return c.MayApprove != nil && c.MayApprove(kind) }

// Deciders works out the rule's facts from the reporting tree and the company's limits.
type Deciders struct {
	team   leadscope.TeamReader
	policy PolicyReader
}

// New wires the rule's readers.
func New(team leadscope.TeamReader, policy PolicyReader) Deciders {
	if team == nil || policy == nil {
		panic("decide: New team and policy required")
	}
	return Deciders{team: team, policy: policy}
}

// Subtree is the members below the caller in the reporting tree (any depth, the caller excluded),
// or nil for the Administrator tier, who is above everyone.
//
// The design's rule is "the decider is an ancestor of the requester in the reports-to chain". A
// requester is in the decider's Subtree (less the decider) exactly when the decider is among the
// requester's hierarchy Ancestors: the two walks follow the same reports_to links in opposite
// directions, with the same depth cap and cycle stop (pinned against the database by
// TestHierarchyReader_AncestorsAreExactlyTheInverseOfSubtree). The decide box reads the Subtree
// once per caller to bound a page of many requesters; the notification of the nearest approver
// walks the requester's Ancestors.
func (d Deciders) Subtree(ctx context.Context, tid tenant.ID, c Caller) ([]membership.ID, error) {
	if commercepolicy.IsAdminTier(c.Rank) {
		return nil, nil
	}
	nodes, err := d.team.Subtree(ctx, tenancy.ID(tid), c.MembershipID.String())
	if err != nil {
		return nil, fmt.Errorf("decide: subtree: %w", err)
	}
	out := []membership.ID{}
	for _, id := range hierarchy.IDs(nodes) {
		if id != c.MembershipID.String() {
			out = append(out, membership.ID(id))
		}
	}
	return out, nil
}

// Policy reads the company's policy.
func (d Deciders) Policy(ctx context.Context, tid tenant.ID) (commercepolicy.Policy, error) {
	p, err := d.policy.ReadPolicy(ctx, tid)
	if err != nil {
		return commercepolicy.Policy{}, fmt.Errorf("decide: read policy: %w", err)
	}
	return p.Policy, nil
}

// Limit is the caller's own limit for kind (bps for a discount, paise for a write-off); nil for no
// limit.
func Limit(p commercepolicy.Policy, c Caller, kind approval.Kind) *int64 {
	if kind == approval.KindDiscount {
		v := int64(p.DiscountLimitBps(c.Rank))
		return &v
	}
	w := p.WriteOffLimit(c.Rank)
	if w.Unlimited {
		return nil
	}
	return &w.Paise
}

// Facts are the rule's facts of one caller, read once per request and applied to many requests.
type Facts struct {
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

// FactsFor reads the caller's facts in full: the policy and the subtree (the decide box and the
// Home window bound their pages by it).
func (d Deciders) FactsFor(ctx context.Context, tid tenant.ID, c Caller) (Facts, error) {
	return d.facts(ctx, tid, c, true)
}

// FactsForRequests reads the caller's facts for a known set of requests: the subtree is walked only
// when one of them is someone else's. On the caller's own requests (the "mine" box, a requester
// reading or withdrawing their own) the walk cannot change the answer: the requester is never a
// decider of their own request, and may always see it.
func (d Deciders) FactsForRequests(ctx context.Context, tid tenant.ID, c Caller, rs ...*approval.Request) (Facts, error) {
	needed := slices.ContainsFunc(rs, func(r *approval.Request) bool { return r.Requester() != c.MembershipID })
	return d.facts(ctx, tid, c, needed)
}

func (d Deciders) facts(ctx context.Context, tid tenant.ID, c Caller, withSubtree bool) (Facts, error) {
	p, err := d.Policy(ctx, tid)
	if err != nil {
		return Facts{}, err
	}
	f := Facts{Caller: c, Policy: p}
	if !withSubtree {
		return f, nil
	}
	if commercepolicy.IsAdminTier(c.Rank) {
		f.aboveAll = true
		return f, nil
	}
	if f.Subtree, err = d.Subtree(ctx, tid, c); err != nil {
		return Facts{}, err
	}
	f.below = make(map[membership.ID]struct{}, len(f.Subtree))
	for _, id := range f.Subtree {
		f.below[id] = struct{}{}
	}
	return f, nil
}

// Decider applies the facts to one request.
func (f Facts) Decider(r *approval.Request) approval.Decider {
	limit := Limit(f.Policy, f.Caller, r.Kind())
	_, below := f.below[r.Requester()]
	return approval.Decider{
		MembershipID:  f.Caller.MembershipID,
		Rank:          f.Caller.Rank,
		Above:         f.aboveAll || below,
		Permitted:     f.Caller.Permitted(r.Kind()),
		LimitCovers:   limit == nil || r.RequestedValue() <= *limit,
		Impersonating: f.Caller.Impersonating,
	}
}

// Candidate is an ACTIVE member who holds a kind's approving permission, with their rank.
type Candidate struct {
	MembershipID membership.ID
	Rank         int
}

// Covers reports whether a member of rank may decide value of kind under the company's limits:
// their tier's limit (the cap for the Administrator tier on a discount, none on a write-off).
func Covers(p commercepolicy.Policy, kind approval.Kind, rank int, value int64) bool {
	c := Caller{Rank: &rank}
	limit := Limit(p, c, kind)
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
func NearestApprover(p commercepolicy.Policy, kind approval.Kind, value int64, requester membership.ID, requesterRank int, chain, admins []Candidate) (membership.ID, bool) {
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

// DecideBox is the filter of the caller's decide box for kind: pending requests of members below
// them, strictly junior, within the caller's limit, never their own. ok is false when the caller
// may decide nothing of the kind (no permission, an impersonation session, or no rank claim).
func (f Facts) DecideBox(kind approval.Kind) (approval.ListFilter, bool) {
	c := f.Caller
	if !c.Permitted(kind) || c.Impersonating || c.Rank == nil {
		return approval.ListFilter{}, false
	}
	return approval.ListFilter{
		Kind: kind, Caller: c.MembershipID, Requesters: f.Subtree,
		CallerRank: *c.Rank, MaxValue: Limit(f.Policy, c, kind),
	}, true
}
