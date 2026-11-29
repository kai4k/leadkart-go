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
	Caller  Caller
	Subtree []membership.ID // nil = above everyone
	Policy  commercepolicy.Policy
}

// FactsFor reads the caller's facts.
func (d Deciders) FactsFor(ctx context.Context, tid tenant.ID, c Caller) (Facts, error) {
	sub, err := d.Subtree(ctx, tid, c)
	if err != nil {
		return Facts{}, err
	}
	p, err := d.Policy(ctx, tid)
	if err != nil {
		return Facts{}, err
	}
	return Facts{Caller: c, Subtree: sub, Policy: p}, nil
}

// Decider applies the facts to one request.
func (f Facts) Decider(r *approval.Request) approval.Decider {
	limit := Limit(f.Policy, f.Caller, r.Kind())
	return approval.Decider{
		MembershipID:  f.Caller.MembershipID,
		Rank:          f.Caller.Rank,
		Above:         f.Subtree == nil || slices.Contains(f.Subtree, r.Requester()),
		Permitted:     f.Caller.Permitted(r.Kind()),
		LimitCovers:   limit == nil || r.RequestedValue() <= *limit,
		Impersonating: f.Caller.Impersonating,
	}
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
