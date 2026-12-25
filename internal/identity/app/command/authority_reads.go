package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// AuthorityReads is the approver queues' read model (satisfies query.ApproverAuthorityReadModel; the write side never imports the query package) over the
// facts loader the approval commands use, so a queue, a decision and a 403 can never disagree.
type AuthorityReads struct{ facts authorityFacts }

// NewAuthorityReads wires the read model.
func NewAuthorityReads(m membership.Repository, r role.Repository, p person.Repository) AuthorityReads {
	if m == nil || r == nil || p == nil {
		panic("command: NewAuthorityReads memberships, roles and persons required")
	}
	return AuthorityReads{facts: authorityFacts{memberships: m, roles: r, persons: p}}
}

// FreshActor is the token's actor with the facts read now.
func (a AuthorityReads) FreshActor(ctx context.Context, tenantID tenancy.ID, token authority.Actor, now time.Time) (authority.Actor, error) {
	return a.facts.freshActor(ctx, tenantID, token, now)
}

// DecidableFilter is the queue's filter in the store's terms.
func (a AuthorityReads) DecidableFilter(actor authority.Actor, tenantID tenancy.ID) permissionrequest.PendingFilter {
	return decidableFilter(actor, tenantID)
}

// ManageableRequesters are the requesters among ids whose sign-in actor may change.
func (a AuthorityReads) ManageableRequesters(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, ids []memberid.ID, now time.Time) (map[memberid.ID]bool, error) {
	loaded, err := a.facts.memberships.GetByIDs(ctx, tenantID, ids)
	if err != nil {
		return nil, fmt.Errorf("load requesters: %w", err)
	}
	results, err := a.facts.projectBatch(ctx, tenantID, loaded, now)
	if err != nil {
		return nil, err
	}
	may := make(map[memberid.ID]bool, len(results))
	for i, r := range results {
		may[loaded[i].ID()] = r.err == nil && actor.MayManageCredentials(r.member) == nil
	}
	return may, nil
}

// Reaches reports whether actor reaches member id of the company: their own record, or one they may
// act on. A member the company lacks is not reached.
func (a AuthorityReads) Reaches(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, id memberid.ID, now time.Time) (bool, error) {
	loaded, err := a.facts.memberships.GetByIDs(ctx, tenantID, []memberid.ID{id})
	if err != nil {
		return false, fmt.Errorf("load member: %w", err)
	}
	if len(loaded) == 0 {
		return false, nil
	}
	if id == actor.MembershipID() {
		return true, nil
	}
	results, err := a.facts.projectBatch(ctx, tenantID, loaded, now)
	if err != nil {
		return false, err
	}
	return results[0].err == nil && actor.MayActOn(results[0].member) == nil, nil
}
