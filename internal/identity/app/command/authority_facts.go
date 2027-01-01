package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// AuthorityLocker serialises every authority-changing write within one tenant
// (ADR 0069): taken FIRST inside the UnitOfWork so the facts a policy decision
// reads (target roles, role permission sets, owner set, manager chain) cannot
// change before the write commits. Consumer-side interface;
// adapters.AuthorityLockPG implements it.
type AuthorityLocker interface {
	LockTenantAuthority(ctx context.Context, tenantID tenancy.ID) error
}

// ErrMemberRolesInconsistent surfaces when a membership's assigned roles
// cannot all be loaded as that tenant's roles, so its rank cannot be decided.
// Wire shape: 409 member_roles_inconsistent. identity.role_assignments
// references identity.roles(id) with no tenant in the key, so such a row can
// exist when it was written outside the commands (an operator repair, a
// restored backup, a role id of another tenant); the commands refuse to guess.
var ErrMemberRolesInconsistent = errors.New("authority: the member's assigned roles cannot be loaded consistently")

// memberRolesInconsistentError is [ErrMemberRolesInconsistent] with the
// membership and the policy's own wording for the log. It deliberately does
// NOT unwrap to the cause: the cause is an authority sentinel (ErrNoAuthority)
// and the wire answer for this state is its own 409, not a 403.
type memberRolesInconsistentError struct {
	membershipID memberid.ID
	cause        error
}

func (e *memberRolesInconsistentError) Error() string {
	return fmt.Sprintf("%s: membership %s: %v", ErrMemberRolesInconsistent, e.membershipID, e.cause)
}

func (e *memberRolesInconsistentError) Is(target error) bool {
	return target == ErrMemberRolesInconsistent
}

// authorityFacts loads the authority-relevant projection of memberships. One
// loader serves every authority command (membership, role, permission
// request); everything it reads joins the caller's UnitOfWork transaction, so
// the facts are exactly the ones the held tenant lock protects.
type authorityFacts struct {
	memberships membership.Repository
	roles       role.Repository
	persons     person.Repository
}

// member projects m through every role it holds (soft-deleted included) and
// its person's state, decided at now. A role set that does not load
// completely is [ErrMemberRolesInconsistent].
func (f authorityFacts) member(ctx context.Context, tenantID tenancy.ID, m *membership.Membership, now time.Time) (authority.Member, error) {
	out, _, err := f.project(ctx, tenantID, m, now)
	return out, err
}

// project is [authorityFacts.member] that also returns the roles it loaded
// (soft-deleted included, exactly the roles m is assigned), so a caller that
// needs the effective permissions does not load them a second time.
func (f authorityFacts) project(ctx context.Context, tenantID tenancy.ID, m *membership.Membership, now time.Time) (authority.Member, []*role.Role, error) {
	if now.IsZero() {
		return authority.Member{}, nil, fmt.Errorf("%w: the decision instant is required", authority.ErrNoAuthority)
	}
	var roles []*role.Role
	if ids := m.RoleAssignments(); len(ids) > 0 {
		var err error
		if roles, err = f.roles.GetByIDsIncludingInactive(ctx, tenantID, ids); err != nil {
			return authority.Member{}, nil, fmt.Errorf("authority facts: load roles: %w", err)
		}
	}
	p, err := f.persons.GetByID(ctx, m.PersonID())
	if err != nil {
		return authority.Member{}, nil, fmt.Errorf("authority facts: load person %s: %w", m.PersonID(), err)
	}
	return memberFrom(m, roles, p, now)
}

// memberFrom is the one place a membership, its roles and its person become an
// authority.Member (the single-member and the batch loaders both end here).
func memberFrom(m *membership.Membership, roles []*role.Role, p *person.Person, now time.Time) (authority.Member, []*role.Role, error) {
	state := authority.NewPersonState(p.IsActive(), p.IsGloballySuspended())
	out, err := authority.MemberOf(m, roles, now, state)
	if err != nil {
		return authority.Member{}, nil, &memberRolesInconsistentError{membershipID: m.ID(), cause: err}
	}
	return out, roles, nil
}

// memberResult is one membership's projection, or why it has none.
type memberResult struct {
	member authority.Member
	err    error
}

// projectMany projects every membership in ms with a FIXED number of reads
// however many there are (see [authorityFacts.projectBatch]); the first
// membership that does not project fails the call.
func (f authorityFacts) projectMany(ctx context.Context, tenantID tenancy.ID, ms []*membership.Membership, now time.Time) ([]authority.Member, error) {
	results, err := f.projectBatch(ctx, tenantID, ms, now)
	if err != nil {
		return nil, err
	}
	out := make([]authority.Member, 0, len(results))
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		out = append(out, r.member)
	}
	return out, nil
}

// projectBatch projects every membership in ms (results in the same order) with
// a FIXED number of reads: one role read for the union of their role ids and one
// person read for the union of their persons (an empty ms reads nothing). A role
// set that is inconsistent or a person that does not load fails only that
// membership's result; a failed read fails the call.
func (f authorityFacts) projectBatch(ctx context.Context, tenantID tenancy.ID, ms []*membership.Membership, now time.Time) ([]memberResult, error) {
	if now.IsZero() {
		return nil, fmt.Errorf("%w: the decision instant is required", authority.ErrNoAuthority)
	}
	if len(ms) == 0 {
		return nil, nil
	}
	var roleIDs []role.ID
	seenRole := make(map[role.ID]struct{})
	personIDs := make([]person.ID, 0, len(ms))
	seenPerson := make(map[person.ID]struct{}, len(ms))
	for _, m := range ms {
		for _, id := range m.RoleAssignments() {
			if _, dup := seenRole[id]; !dup {
				seenRole[id] = struct{}{}
				roleIDs = append(roleIDs, id)
			}
		}
		if _, dup := seenPerson[m.PersonID()]; !dup {
			seenPerson[m.PersonID()] = struct{}{}
			personIDs = append(personIDs, m.PersonID())
		}
	}
	byRole := make(map[role.ID]*role.Role, len(roleIDs))
	if len(roleIDs) > 0 {
		loaded, err := f.roles.GetByIDsIncludingInactive(ctx, tenantID, roleIDs)
		if err != nil {
			return nil, fmt.Errorf("authority facts: load roles: %w", err)
		}
		for _, r := range loaded {
			byRole[r.ID()] = r
		}
	}
	persons, err := f.persons.GetByIDs(ctx, personIDs)
	if err != nil {
		return nil, fmt.Errorf("authority facts: load persons: %w", err)
	}
	out := make([]memberResult, 0, len(ms))
	for _, m := range ms {
		p, ok := persons[m.PersonID()]
		if !ok {
			out = append(out, memberResult{err: fmt.Errorf("authority facts: load person %s: %w", m.PersonID(), person.ErrNotFound)})
			continue
		}
		roles := make([]*role.Role, 0, len(m.RoleAssignments()))
		for _, id := range m.RoleAssignments() {
			if r, ok := byRole[id]; ok {
				roles = append(roles, r)
			}
		}
		member, _, err := memberFrom(m, roles, p, now)
		out = append(out, memberResult{member: member, err: err})
	}
	return out, nil
}

// memberByID loads a membership and projects it. membership.ErrNotFound
// passes through unchanged.
func (f authorityFacts) memberByID(ctx context.Context, tenantID tenancy.ID, id memberid.ID, now time.Time) (*membership.Membership, authority.Member, error) {
	m, err := f.memberships.GetByID(ctx, tenantID, id)
	if err != nil {
		return nil, authority.Member{}, err
	}
	out, err := f.member(ctx, tenantID, m, now)
	if err != nil {
		return nil, authority.Member{}, err
	}
	return m, out, nil
}

// noMemberToDecide reports whether err from [authorityFacts.memberByID] means there is no member
// the policy can decide on, as opposed to a read that failed.
func noMemberToDecide(err error) bool {
	return errors.Is(err, membership.ErrNotFound) || errors.Is(err, person.ErrNotFound) || errors.Is(err, ErrMemberRolesInconsistent)
}

// role loads a role of the tenant by id, soft-deleted ones included (the
// policy decides what a deleted role may still be used for). role.ErrNotFound
// when the tenant has no such row.
func (f authorityFacts) role(ctx context.Context, tenantID tenancy.ID, id role.ID) (*role.Role, error) {
	got, err := f.roles.GetByIDsIncludingInactive(ctx, tenantID, []role.ID{id})
	if err != nil {
		return nil, fmt.Errorf("authority facts: load role: %w", err)
	}
	for _, r := range got {
		if r.ID() == id {
			return r, nil
		}
	}
	return nil, role.ErrNotFound
}

// owners lists every membership of the tenant holding the system Company Owner
// role (active or not), each projected like any other member.
func (f authorityFacts) owners(ctx context.Context, tenantID tenancy.ID, now time.Time) ([]authority.Member, error) {
	ownerRole, err := f.roles.GetByTenantAndName(ctx, tenantID, role.SystemRoles.Tenant.CompanyOwner)
	if errors.Is(err, role.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("authority facts: owner role: %w", err)
	}
	if !ownerRole.IsCompanyOwner() {
		return nil, nil
	}
	all, err := f.memberships.ListForTenant(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("authority facts: list members: %w", err)
	}
	var out []authority.Member
	for _, m := range all {
		if !slices.Contains(m.RoleAssignments(), ownerRole.ID()) {
			continue
		}
		o, err := f.member(ctx, tenantID, m, now)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// currentManager is the Member that sub reports to. found is false when sub
// has no manager, and also when its manager cannot be loaded: the policy then
// denies (a member with a manager is never decided without it), see [asCurrent].
func (f authorityFacts) currentManager(ctx context.Context, tenantID tenancy.ID, sub *membership.Membership, now time.Time) (cur authority.Member, found bool, err error) {
	if sub.ReportsTo().IsZero() {
		return authority.Member{}, false, nil
	}
	_, cur, err = f.memberByID(ctx, tenantID, sub.ReportsTo(), now)
	if errors.Is(err, membership.ErrNotFound) {
		return authority.Member{}, false, nil
	}
	if err != nil {
		return authority.Member{}, false, err
	}
	return cur, true, nil
}

// withEffectiveManager returns mem (the projection of m) carrying the nearest ACTIVE member above
// it as its approver (ADR 0076 H5, W10; amends ADR 0069 D8): the stored manager when they are
// still active, else the manager above them, and so on, stopping at the reporting-depth cap. A
// member with nobody active above keeps the stored link, and the Administrator tier decides by
// rank. The stored link is never written. A manager whose roles do not load consistently is not
// guessed about: the walk stops and the stored link stands.
func (f authorityFacts) withEffectiveManager(ctx context.Context, tenantID tenancy.ID, m *membership.Membership, mem authority.Member, now time.Time) (authority.Member, error) {
	id, found, err := f.effectiveManagerID(ctx, tenantID, m, now)
	if err != nil || !found {
		return mem, err
	}
	return mem.WithEffectiveManager(id), nil
}

// effectiveManagerID walks up from m and returns the nearest active member above it. found is
// false when nobody above is active (or the chain cannot be read), which is not an error.
func (f authorityFacts) effectiveManagerID(ctx context.Context, tenantID tenancy.ID, m *membership.Membership, now time.Time) (id memberid.ID, found bool, err error) {
	cur := m.ReportsTo()
	for range hierarchy.MaxReportingDepth {
		if cur.IsZero() {
			return "", false, nil
		}
		up, upMember, err := f.memberByID(ctx, tenantID, cur, now)
		switch {
		case errors.Is(err, membership.ErrNotFound), errors.Is(err, ErrMemberRolesInconsistent):
			return "", false, nil
		case err != nil:
			return "", false, err
		case upMember.IsActive():
			return up.ID(), true, nil
		}
		cur = up.ReportsTo()
	}
	return "", false, nil
}

// asCurrent is the policy's "current manager" argument: nil only when there is
// none to give.
func asCurrent(cur authority.Member, found bool) *authority.Member {
	if !found {
		return nil
	}
	return &cur
}

// rejectManagerCycle walks the proposed manager's chain upward; reaching the
// subordinate means the new link would close a cycle. Rank ordering alone
// cannot prevent cycles because ranks change after links exist. It also refuses
// a tree deeper than [hierarchy.MaxReportingDepth] (ADR 0076 H8): the manager's
// depth from its root, plus one, plus the height of the subtree under the
// subordinate.
func (f authorityFacts) rejectManagerCycle(ctx context.Context, tenantID tenancy.ID, manager *membership.Membership, subordinate memberid.ID) error {
	depth, err := f.depthAbove(ctx, tenantID, manager, subordinate)
	if err != nil {
		return err
	}
	return f.rejectTooDeep(ctx, tenantID, subordinate, depth)
}

// depthAbove walks the manager's chain upward and answers how many members sit above it. Reaching
// subordinate means the new link would close a cycle (a zero subordinate, a member not stored yet,
// is never reached); a chain longer than [hierarchy.MaxReportingDepth] is refused. Both are
// [authority.ErrManagerNotEligible].
func (f authorityFacts) depthAbove(ctx context.Context, tenantID tenancy.ID, manager *membership.Membership, subordinate memberid.ID) (int, error) {
	cur := manager.ReportsTo()
	depth := 0 // how many members sit above the manager
	for range hierarchy.MaxReportingDepth {
		if cur.IsZero() {
			return depth, nil
		}
		if cur == subordinate {
			return 0, fmt.Errorf("%w: the reporting line would form a cycle", authority.ErrManagerNotEligible)
		}
		next, err := f.memberships.GetByID(ctx, tenantID, cur)
		if errors.Is(err, membership.ErrNotFound) {
			return depth, nil
		}
		if err != nil {
			return 0, fmt.Errorf("authority facts: manager chain: %w", err)
		}
		depth++
		cur = next.ReportsTo()
	}
	return 0, fmt.Errorf("%w: reporting line deeper than %d levels", authority.ErrManagerNotEligible, hierarchy.MaxReportingDepth)
}

// rejectTooDeep refuses the link when the subordinate, sitting one below a manager that has
// managerDepth members above it, would put the deepest member under them past the cap.
func (f authorityFacts) rejectTooDeep(ctx context.Context, tenantID tenancy.ID, subordinate memberid.ID, managerDepth int) error {
	height, err := f.memberships.GetSubtreeHeight(ctx, tenantID, subordinate)
	if err != nil {
		return fmt.Errorf("authority facts: subtree height: %w", err)
	}
	if managerDepth+1+height > hierarchy.MaxReportingDepth {
		return fmt.Errorf("%w: reporting line deeper than %d levels", authority.ErrManagerNotEligible, hierarchy.MaxReportingDepth)
	}
	return nil
}

// loadedHolders is a role's holders as one command loaded them: the raw
// memberships (any status; the command writes through them) and the projections
// the policy decides on.
type loadedHolders struct {
	memberships []*membership.Membership
	set         authority.RoleHolders
}

// roleHolders loads the members that hold roleID, once per command, with a FIXED
// number of repository reads whatever their count: the holders (ListHoldingRole,
// any status), one role read and one person read ([authorityFacts.projectMany]).
// With withReporting (a re-level) it also reads the reporting neighbours of the
// holders that do not hold the role themselves, their managers and direct
// reports, which the reporting rule needs, with ONE more targeted read
// (ListReportingLinks); the cost is bounded by the holders' reporting lines
// (their direct reports plus their distinct managers), never by the size of the
// tenant.
func (f authorityFacts) roleHolders(ctx context.Context, tenantID tenancy.ID, roleID role.ID, now time.Time, withReporting bool) (loadedHolders, error) {
	holders, err := f.memberships.ListHoldingRole(ctx, tenantID, roleID)
	if err != nil {
		return loadedHolders{}, fmt.Errorf("list holders: %w", err)
	}
	var linked []*membership.Membership
	if withReporting && len(holders) > 0 {
		holderIDs := make([]memberid.ID, 0, len(holders))
		for _, m := range holders {
			holderIDs = append(holderIDs, m.ID())
		}
		if linked, err = f.memberships.ListReportingLinks(ctx, tenantID, holderIDs); err != nil {
			return loadedHolders{}, fmt.Errorf("list reporting links: %w", err)
		}
	}
	projected, err := f.projectMany(ctx, tenantID, slices.Concat(holders, linked), now)
	if err != nil {
		return loadedHolders{}, err
	}
	return loadedHolders{
		memberships: holders,
		set:         authority.RoleHolders{Holders: projected[:len(holders)], Linked: projected[len(holders):]},
	}, nil
}

// authorityWriter bundles one UnitOfWork + the tenant authority lock + facts.
type authorityWriter struct {
	uow   pg.UnitOfWork
	lock  AuthorityLocker
	facts authorityFacts
	now   func() time.Time
	// logins is set on the writers of commands that end a member's access tokens
	// ([authorityWriter.rotating]); nil on the others.
	logins login.Repository
	// newStamp mints the stamp those commands rotate to; set together with logins.
	newStamp func() person.SecurityStamp
}

func newAuthorityWriter(ctor string, uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, now func() time.Time) authorityWriter {
	if uow == nil || lock == nil || m == nil || r == nil || p == nil {
		panic("command: " + ctor + " uow, lock, memberships, roles and persons required")
	}
	if now == nil {
		panic("command: newAuthorityWriter now required")
	}
	return authorityWriter{uow: uow, lock: lock, facts: authorityFacts{memberships: m, roles: r, persons: p}, now: now}
}

// rotating is w with the logins whose stamps its command rotates (ADR 0079 amendment: the
// security stamp is the login's, one per membership).
func (w authorityWriter) rotating(ctor string, l login.Repository, newStamp func() person.SecurityStamp) authorityWriter {
	if l == nil || newStamp == nil {
		panic("command: " + ctor + " logins and newStamp required")
	}
	w.logins, w.newStamp = l, newStamp
	return w
}

// newTenantLockWriter is the writer of a command that needs the tenant authority
// lock and the transaction but decides nothing about anyone's authority (a
// requester withdrawing their own request): it is only ever run with the zero
// actor, which [authorityFacts.freshActor] passes through without a read, so it
// carries no facts.
func newTenantLockWriter(ctor string, uow pg.UnitOfWork, lock AuthorityLocker, now func() time.Time) authorityWriter {
	if uow == nil || lock == nil {
		panic("command: " + ctor + " uow and lock required")
	}
	if now == nil {
		panic("command: newTenantLockWriter now required")
	}
	return authorityWriter{uow: uow, lock: lock, now: now}
}

// freshActor is the actor the policy decides with: the token's actor narrowed
// by the actor's own membership read INSIDE the locked transaction. The more
// junior of the token's rank and the stored rank, and the intersection of the
// token's permissions with the ones resolved now from the stored roles and
// overrides: a token can only ever lose authority relative to the stored
// facts, never gain it. A membership that is missing, inactive, or whose
// person cannot act yields the zero actor, which denies every decision.
//
// Actors that need no fresh read ([authority.Actor.NeedsFreshFacts]: the zero
// actor, super users, impersonation sessions, operators under the cross-tenant
// exemption) are returned as they are.
func (f authorityFacts) freshActor(ctx context.Context, tenantID tenancy.ID, token authority.Actor, now time.Time) (authority.Actor, error) {
	if !token.NeedsFreshFacts(tenantID) {
		return token, nil
	}
	m, err := f.memberships.GetByID(ctx, tenantID, token.MembershipID())
	if errors.Is(err, membership.ErrNotFound) {
		return authority.Actor{}, fmt.Errorf("%w: the acting member no longer exists in this tenant", authority.ErrNoAuthority)
	}
	if err != nil {
		return authority.Actor{}, fmt.Errorf("authority facts: load acting member: %w", err)
	}
	fresh, roles, err := f.project(ctx, tenantID, m, now)
	if errors.Is(err, ErrMemberRolesInconsistent) {
		return authority.Actor{}, fmt.Errorf("%w: the acting member's roles cannot be decided", authority.ErrNoAuthority)
	}
	if err != nil {
		return authority.Actor{}, err
	}
	live := make([]*role.Role, 0, len(roles))
	var viaRoles []string
	for _, r := range roles {
		if r.IsActive() {
			live = append(live, r)
			viaRoles = append(viaRoles, authority.PermissionNames(r.Permissions())...)
		}
	}
	narrowed := token.NarrowedBy(fresh, permission.Names(m.EffectivePermissions(live, now)), viaRoles)
	if !narrowed.Valid() {
		return authority.Actor{}, fmt.Errorf("%w: the acting member cannot act", authority.ErrNoAuthority)
	}
	return narrowed, nil
}

// locked runs fn in ONE transaction under the TARGET tenant's row-level
// security scope (the tenant is bound from tenantID, whatever the request
// context carried), after taking that tenant's authority lock. It is the one
// place every authority command passes through, so it is also the one place
// the acting member is re-read: fn receives the actor the policy must decide
// with ([authorityFacts.freshActor]) and MUST NOT use the token's actor. A
// zero actor is passed through untouched (it denies every decision).
func (w authorityWriter) locked(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, now time.Time, fn func(ctx context.Context, actor authority.Actor) error) error {
	ctx = tenancy.WithID(ctx, tenancy.ID(tenantID.String()))
	return w.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := w.lock.LockTenantAuthority(ctx, tenantID); err != nil {
			return fmt.Errorf("authority lock: %w", err)
		}
		fresh, err := w.facts.freshActor(ctx, tenantID, actor, now)
		if err != nil {
			return err
		}
		return fn(ctx, fresh)
	})
}

// errNothingToWrite is what a decide function returns, after the policy said
// yes, to say the change would leave the target exactly as it is: nothing is
// written, no event recorded, nothing rotated, and the command succeeds.
var errNothingToWrite = errors.New("authority: nothing to write")

// updateMember loads the target under the lock, projects its facts, and lets
// decide authorise + mutate it with the fresh actor. A decide that returns
// [errNothingToWrite] leaves the row unwritten (the lock on it is still held).
func (w authorityWriter) updateMember(ctx context.Context, tenantID tenancy.ID, id memberid.ID, actor authority.Actor, now time.Time,
	decide func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error) error {
	return w.locked(ctx, tenantID, actor, now, func(ctx context.Context, actor authority.Actor) error {
		return w.facts.memberships.UpdateByID(ctx, tenantID, id, func(m *membership.Membership) (bool, error) {
			target, err := w.facts.member(ctx, tenantID, m, now)
			if err != nil {
				return false, err
			}
			switch err := decide(ctx, actor, m, target); {
			case errors.Is(err, errNothingToWrite):
				return false, nil
			case err != nil:
				return false, err
			}
			return true, nil
		})
	})
}

// decideRequest persists a permission-request decision (approve, deny, cancel)
// on the request row, which UpdateByID locks (FOR NO KEY UPDATE) so every writer
// of one request serialises. It is the one place a request decision is written
// and it is only ever called inside [authorityWriter.locked], i.e. under the
// tenant authority lock; the fitness test pins both.
func (w authorityWriter) decideRequest(ctx context.Context, requests permissionrequest.Repository, tenantID tenancy.ID, id permissionrequest.ID,
	fn func(*permissionrequest.Request) (bool, error)) error {
	return requests.UpdateByID(ctx, tenantID, id, fn)
}

// rotateStampIfChanged ends the access tokens of m's login when the mutation
// just applied to m recorded an authority change (a role, the overrides or the
// status; an idempotent no-op records nothing and rotates nothing). It runs in
// the command's own transaction, so the change and the rotation commit or roll
// back together; the event it records makes the subscriber evict the cached
// stamp, and the member's next request answers 401 stale_token. It is the one
// rotation call every authority command uses; manager changes and profile edits
// do NOT call it.
func (w authorityWriter) rotateStampIfChanged(ctx context.Context, m *membership.Membership, reason string, now time.Time) error {
	if !m.HasPendingEvents() {
		return nil
	}
	return w.rotateStamp(ctx, m, reason, now)
}

// rotateStamp rotates the security stamp of m's login in the caller's transaction
// (the one mechanism: Login.RotateSecurityStamp and its event). The person's
// logins in other companies keep theirs (ADR 0079 amendment).
func (w authorityWriter) rotateStamp(ctx context.Context, m *membership.Membership, reason string, now time.Time) error {
	if w.logins == nil {
		return errors.New("rotate security stamp: the writer has no logins")
	}
	err := w.logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.RotateSecurityStamp(reason, w.newStamp(), now)
	})
	if err != nil {
		return fmt.Errorf("rotate security stamp: %w", err)
	}
	return nil
}

// translateAuthorityWrite maps repository sentinels to command sentinels;
// authority errors pass through wrapped (errors.Is still matches).
func translateAuthorityWrite(op string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, membership.ErrNotFound):
		return ErrUserNotFound
	case errors.Is(err, role.ErrNotFound):
		return ErrRoleNotFound
	case errors.Is(err, role.ErrNameTaken):
		return ErrRoleNameTaken
	}
	return fmt.Errorf("%s: %w", op, err)
}

// lockPerson holds the person's row against person writers for the rest of the transaction. Order
// everywhere: tenant authority lock, membership row, THEN person row, then the rows that hang off
// the person (email-change request, MFA, session).
func (w authorityWriter) lockPerson(ctx context.Context, id person.ID) error {
	if err := w.facts.persons.UpdateByID(ctx, id, func(*person.Person) (bool, error) { return false, nil }); err != nil {
		return fmt.Errorf("lock person %s: %w", id, err)
	}
	return nil
}
