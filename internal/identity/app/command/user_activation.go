package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ActivationBatchMax is how many members one activation call activates: each person keeping no login
// costs one Argon2id hash, made before the transaction, so the cap bounds the call's time.
const ActivationBatchMax = 50

// Why a member was not activated; the wire codes of the answer. A refusal of the policy is
// [SkipInsufficientRank] (the caller does not outrank the member, or the member's sign-in is
// LeadKart staff's) or [SkipForbidden] (any other refusal: the caller themself, ...).
const (
	// SkipNotInactive: the member is Active already.
	SkipNotInactive = "not_inactive"
	// SkipLeft: the member has left; the way back is a reactivation.
	SkipLeft = "left"
	// SkipNotFound: no member of this company has the id.
	SkipNotFound = "not_found"
	// SkipChanged: the member changed between the check and the transaction (no longer switched
	// off, or no longer keeping a login elsewhere while no password was prepared); nothing was
	// written for them, and the next call decides them again.
	SkipChanged = "changed"
)

// activationListPage is how many switched-off members one read of "activate all" lists.
const activationListPage = 500

// ErrActivationRequestInvalid is a request that names neither members nor all switched-off ones,
// names both, names more than [ActivationBatchMax] members or one twice. Wire shape: 400.
var ErrActivationRequestInvalid = errors.New("activate_users: name 1 to 50 distinct members or all switched-off ones, not both")

// ActivateUsersCommand activates switched-off members of TenantID (ADR 0079): exactly one of
// MembershipIDs (1 to [ActivationBatchMax] distinct ids) or AllInactive (every switched-off member,
// oldest first, [ActivationBatchMax] a call). Reason is optional.
type ActivateUsersCommand struct {
	TenantID      tenant.ID
	MembershipIDs []membership.ID
	AllInactive   bool
	Reason        string
	// Actor is built once by the port via authn.AuthorityFrom; the zero value denies.
	Actor authority.Actor
}

// ActivatedUser is one member the call activated, named from their person (pre-flight F3: the
// answer alone names everyone it activated). TemporaryPassword is set, shown once, when the person
// kept no login elsewhere; PersonExisted when they did ([keepsSharedLogin]).
type ActivatedUser struct {
	MembershipID      membership.ID
	DisplayName       string
	Email             string
	TemporaryPassword string
	PersonExisted     bool
}

// SkippedUser is one named member the call did not activate, and why (the Skip* codes), named from
// their person when the company has them (review M5; empty for [SkipNotFound]).
type SkippedUser struct {
	MembershipID membership.ID
	Code         string
	DisplayName  string
	Email        string
}

// ActivateUsersResult is what one call did. Remaining is how many switched-off members the caller
// may activate are left after this call (AllInactive; zero for named ids); NotAllowed how many
// switched-off members the caller may not activate (AllInactive), never counted in Remaining.
type ActivateUsersResult struct {
	Activated  []ActivatedUser
	Skipped    []SkippedUser
	Remaining  int
	NotAllowed int
}

// ActivateUsersHandler activates switched-off members in bulk (ADR 0079). Activation gives a
// person back a company, so it is decided like a reactivation ([authority.Actor.MayReturnMember])
// and, for a person who keeps no login elsewhere ([keepsSharedLogin]), issues a fresh temporary password the way a
// reactivation does ([joiningCredentials], ADR 0078 and pre-flight F7): their own password, an
// expired temporary one or none at all, it never matters. A person still with another company
// keeps their login (person_existed): it is theirs and in use there.
type ActivateUsersHandler struct {
	w        authorityWriter
	temp     temporaryPasswords
	families refreshtoken.Repository
}

// NewActivateUsersHandler wires the handler. families (ended with the old credential), tenants
// (the company's password policy) and attempts (the per-acting-person budget, config
// user_activation) are required, as for [NewReactivateUserHandler]. `now` nil → time.Now.
func NewActivateUsersHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository,
	families refreshtoken.Repository, tenants tenant.Repository, attempts AttemptLimiter, now func() time.Time,
) ActivateUsersHandler {
	if families == nil || tenants == nil || attempts == nil {
		panic("command: NewActivateUsersHandler families, tenants and the attempt budget required")
	}
	return ActivateUsersHandler{w: newAuthorityWriter("NewActivateUsersHandler", uow, lock, m, r, p, now),
		temp: temporaryPasswords{tenants: tenants, attempts: attempts}, families: families}
}

// WithArgonGate hashes under g; a saturated gate refuses with [argon2.ErrBusy] (503).
func (h ActivateUsersHandler) WithArgonGate(g *argon2.Gate) ActivateUsersHandler {
	h.temp.gate = g
	return h
}

// WithTemporaryPasswordTTL sets how long a temporary password signs in (config
// identity.temporary_password_ttl); zero keeps [DefaultTemporaryPasswordTTL].
func (h ActivateUsersHandler) WithTemporaryPasswordTTL(d time.Duration) ActivateUsersHandler {
	h.temp.ttl = d
	return h
}

// activationCandidate is one member the precheck took, and the password prepared for their person
// (none when the person keeps their login elsewhere).
type activationCandidate struct {
	m     *membership.Membership
	plain string
	hash  person.PasswordHash
}

// activationPlan is what the precheck decided, outside any transaction. persons maps each
// candidate member to their person (the skipped are named from it).
type activationPlan struct {
	taken      []activationCandidate
	skipped    []SkippedUser
	remaining  int
	notAllowed int
	persons    map[membership.ID]person.ID
}

// Handle activates the members cmd names, all or nothing:
//
//  1. [authority.Actor.MayReturnMembersIn] on the token's actor, before anything (never in an
//     impersonation session), then one attempt from the acting person's budget, whatever the count;
//  2. the precheck, outside any transaction: the candidates (the named ids, or every switched-off
//     member oldest first), the reactivation decision per member, the first [ActivationBatchMax]
//     allowed taken, and for each one whose person keeps no login elsewhere a temporary
//     password made and hashed;
//  3. one transaction under the tenant authority lock: per member in id order the decision again on
//     the fresh actor and the member as committed, the person row, the activation and the
//     credential step. A member who changed since the precheck is [SkipChanged] and not touched;
//     any other failure rolls the whole call back and answers no password.
func (h ActivateUsersHandler) Handle(ctx context.Context, cmd ActivateUsersCommand) (ActivateUsersResult, error) {
	if cmd.TenantID.IsZero() {
		return ActivateUsersResult{}, errors.New("activate_users: tenant id required")
	}
	if !cmd.Actor.Valid() {
		return ActivateUsersResult{}, authority.ErrNoAuthority
	}
	if err := validActivationRequest(cmd); err != nil {
		return ActivateUsersResult{}, err
	}
	if err := cmd.Actor.MayReturnMembersIn(cmd.TenantID); err != nil {
		return ActivateUsersResult{}, fmt.Errorf("activate_users: %w", err)
	}
	if err := h.temp.spend(cmd.Actor); err != nil {
		return ActivateUsersResult{}, err
	}
	now := h.w.now()
	plan, err := h.precheck(ctx, cmd, now)
	if err != nil {
		return ActivateUsersResult{}, err
	}
	if err := h.preparePasswords(ctx, cmd.TenantID, plan.taken); err != nil {
		return ActivateUsersResult{}, err
	}
	activated, skipped, err := h.activate(ctx, cmd, plan.taken, now)
	if err != nil {
		return ActivateUsersResult{}, translateAuthorityWrite("activate_users", err)
	}
	all, err := h.nameSkipped(ctx, append(plan.skipped, skipped...), plan.persons)
	if err != nil {
		return ActivateUsersResult{}, err
	}
	return ActivateUsersResult{Activated: activated, Skipped: all, Remaining: plan.remaining, NotAllowed: plan.notAllowed}, nil
}

// nameSkipped names each skipped member the company has from their person (one read for all,
// review M5), so the answer alone names everyone it reports.
func (h ActivateUsersHandler) nameSkipped(ctx context.Context, skipped []SkippedUser, persons map[membership.ID]person.ID) ([]SkippedUser, error) {
	ids := make([]person.ID, 0, len(skipped))
	for _, s := range skipped {
		if id, ok := persons[s.MembershipID]; ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return skipped, nil
	}
	found, err := h.w.facts.persons.GetByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("activate_users: name the skipped members: %w", err)
	}
	for i, s := range skipped {
		if p, ok := found[persons[s.MembershipID]]; ok {
			skipped[i].DisplayName, skipped[i].Email = p.DisplayName(), p.Email().String()
		}
	}
	return skipped, nil
}

// validActivationRequest is the shape of the request: exactly one of 1 to [ActivationBatchMax]
// distinct ids or all switched-off members.
func validActivationRequest(cmd ActivateUsersCommand) error {
	switch n := len(cmd.MembershipIDs); {
	case cmd.AllInactive && n > 0, !cmd.AllInactive && n == 0, n > ActivationBatchMax:
		return ErrActivationRequestInvalid
	}
	seen := make(map[membership.ID]struct{}, len(cmd.MembershipIDs))
	for _, id := range cmd.MembershipIDs {
		if _, dup := seen[id]; dup || id.IsZero() {
			return ErrActivationRequestInvalid
		}
		seen[id] = struct{}{}
	}
	return nil
}

// precheck decides the call on the token's actor and the members as read now, before any password
// is hashed: who is taken, who is skipped (named ids) or not allowed (all switched-off), and how
// many allowed members remain for the next call.
func (h ActivateUsersHandler) precheck(ctx context.Context, cmd ActivateUsersCommand, now time.Time) (activationPlan, error) {
	var plan activationPlan
	candidates, err := h.candidates(ctx, cmd)
	if err != nil {
		return activationPlan{}, err
	}
	plan.persons = make(map[membership.ID]person.ID, len(candidates))
	for _, m := range candidates {
		plan.persons[m.ID()] = m.PersonID()
	}
	if !cmd.AllInactive {
		for _, id := range cmd.MembershipIDs {
			if !slices.ContainsFunc(candidates, func(m *membership.Membership) bool { return m.ID() == id }) {
				plan.skipped = append(plan.skipped, SkippedUser{MembershipID: id, Code: SkipNotFound})
			}
		}
	}
	projected, err := h.w.facts.projectBatch(ctx, cmd.TenantID, candidates, now)
	if err != nil {
		return activationPlan{}, err
	}
	var allowed []*membership.Membership
	for i, m := range candidates {
		code, err := activationRefusal(cmd.Actor, m, projected[i])
		switch {
		case err != nil:
			return activationPlan{}, translateAuthorityWrite("activate_users", err)
		case code == "":
			allowed = append(allowed, m)
		case cmd.AllInactive:
			plan.notAllowed++
		default:
			plan.skipped = append(plan.skipped, SkippedUser{MembershipID: m.ID(), Code: code})
		}
	}
	if len(allowed) > ActivationBatchMax {
		plan.remaining = len(allowed) - ActivationBatchMax
		allowed = allowed[:ActivationBatchMax]
	}
	for _, m := range allowed {
		plan.taken = append(plan.taken, activationCandidate{m: m})
	}
	return plan, nil
}

// candidates are the members the call is about: the named ones found in the company (in the order
// named), or every switched-off member, oldest first (joined_at, then id).
func (h ActivateUsersHandler) candidates(ctx context.Context, cmd ActivateUsersCommand) ([]*membership.Membership, error) {
	if !cmd.AllInactive {
		found, err := h.w.facts.memberships.GetByIDs(ctx, cmd.TenantID, cmd.MembershipIDs)
		if err != nil {
			return nil, fmt.Errorf("activate_users: load members: %w", err)
		}
		byID := make(map[membership.ID]*membership.Membership, len(found))
		for _, m := range found {
			byID[m.ID()] = m
		}
		out := make([]*membership.Membership, 0, len(found))
		for _, id := range cmd.MembershipIDs {
			if m, ok := byID[id]; ok {
				out = append(out, m)
			}
		}
		return out, nil
	}
	var out []*membership.Membership
	beforeAt, beforeID := pagination.FirstPageSortValue(), pagination.FirstPageID
	for {
		page, err := h.w.facts.memberships.ListForTenantPageByStatus(ctx, cmd.TenantID, membership.FilterInactive, beforeAt, beforeID, activationListPage)
		if err != nil {
			return nil, fmt.Errorf("activate_users: list switched-off members: %w", err)
		}
		out = append(out, page...)
		if len(page) < activationListPage {
			break
		}
		last := page[len(page)-1]
		beforeAt, beforeID = last.JoinedAt(), last.ID().String()
	}
	slices.SortFunc(out, func(a, b *membership.Membership) int {
		return cmp.Or(a.JoinedAt().Compare(b.JoinedAt()), cmp.Compare(a.ID(), b.ID()))
	})
	return out, nil
}

// activationRefusal is the activation decision on actor and member m: the code m is skipped with,
// or "" when m may be activated. A member whose roles cannot be decided is [SkipForbidden]; an
// error that is not a refusal stays an error.
func activationRefusal(actor authority.Actor, m *membership.Membership, target memberResult) (string, error) {
	if target.err != nil {
		if errors.Is(target.err, ErrMemberRolesInconsistent) {
			return SkipForbidden, nil
		}
		return "", target.err
	}
	if code, err := returnSkipCode(actor.MayReturnMember(target.member, m.PersonID())); code != "" || err != nil {
		return code, err
	}
	switch m.Status() {
	case membership.StatusActive:
		return SkipNotInactive, nil
	case membership.StatusLeft:
		return SkipLeft, nil
	}
	return "", nil
}

// returnSkipCode is [skipCode] for the reactivation decision: a member whose sign-in is LeadKart
// staff's (an owner, a super-admin member) is one the caller does not outrank.
func returnSkipCode(err error) (string, error) {
	if errors.Is(err, authority.ErrCredentialsStaffOnly) {
		return SkipInsufficientRank, nil
	}
	return skipCode(err)
}

// preparePasswords makes and hashes a temporary password for each taken member whose person keeps
// no login elsewhere ([keepsSharedLogin]), before the transaction: hashing holds no lock. The person
// and their other companies are read outside the transaction; the transaction reads them again.
func (h ActivateUsersHandler) preparePasswords(ctx context.Context, tenantID tenant.ID, taken []activationCandidate) error {
	var policy *tenant.PasswordPolicy
	for i := range taken {
		keeps, err := h.keepsLogin(ctx, taken[i].m.PersonID(), tenantID)
		if err != nil {
			return err
		}
		if keeps {
			continue
		}
		if policy == nil {
			p, err := h.temp.policy(ctx, tenantID)
			if err != nil {
				return err
			}
			policy = &p
		}
		if taken[i].plain, taken[i].hash, err = h.temp.issue(ctx, *policy); err != nil {
			return err
		}
	}
	return nil
}

// keepsLogin is [keepsSharedLogin] on the person and their memberships as read now, outside any
// transaction (the transaction decides again under the person row, [lockReturning]).
func (h ActivateUsersHandler) keepsLogin(ctx context.Context, id person.ID, tenantID tenant.ID) (bool, error) {
	p, err := h.w.facts.persons.GetByID(ctx, id)
	if err != nil {
		return false, fmt.Errorf("activate_users: read the person: %w", err)
	}
	all, err := h.w.facts.memberships.ListAllForPerson(ctx, id)
	if err != nil {
		return false, fmt.Errorf("activate_users: read the person's companies: %w", err)
	}
	refs := make([]membership.Ref, 0, len(all))
	for _, m := range all {
		refs = append(refs, membership.RefOf(m))
	}
	return keepsSharedLogin(p, refs, tenantID), nil
}

// activate is the transaction: one, under the tenant authority lock, over every taken member in id
// order (the lock order of every writer: authority lock, membership row, person row). Each member
// goes through [authorityWriter.updateMember] on a unit of work that joins this transaction (the
// lock is taken again in it, and the acting member read again).
func (h ActivateUsersHandler) activate(ctx context.Context, cmd ActivateUsersCommand, taken []activationCandidate, now time.Time) ([]ActivatedUser, []SkippedUser, error) {
	if len(taken) == 0 {
		return nil, nil, nil
	}
	slices.SortFunc(taken, func(a, b activationCandidate) int { return cmp.Compare(a.m.ID(), b.m.ID()) })
	joined := h.w
	joined.uow = joiningUnitOfWork{h.w.uow}
	joining := joiningCredentials{families: h.families, ttl: h.temp.ttl}
	var activated []ActivatedUser
	var skipped []SkippedUser
	err := h.w.locked(ctx, cmd.TenantID, cmd.Actor, now, func(ctx context.Context, _ authority.Actor) error {
		for _, c := range taken {
			var done *ActivatedUser
			code := ""
			err := joined.updateMember(ctx, cmd.TenantID, c.m.ID(), cmd.Actor, now, func(ctx context.Context, actor authority.Actor, m *membership.Membership, target authority.Member) error {
				var err error
				if code, err = activationRefusal(actor, m, memberResult{member: target}); err != nil || code != "" {
					if code == SkipNotInactive || code == SkipLeft {
						code = SkipChanged
					}
					return cmp.Or(err, errNothingToWrite)
				}
				back, err := lockReturning(ctx, joined.facts.persons, joined.facts.memberships, m.PersonID(), email.Address{}, cmd.TenantID)
				if err != nil {
					return err
				}
				if !back.keepsLogin && c.hash.IsZero() {
					code = SkipChanged
					return errNothingToWrite
				}
				if err := m.Activate(cmd.Reason, now); err != nil {
					return err
				}
				done = &ActivatedUser{MembershipID: m.ID(), DisplayName: back.person.DisplayName(),
					Email: back.person.Email().String(), PersonExisted: back.keepsLogin}
				if back.keepsLogin {
					return nil
				}
				done.TemporaryPassword = c.plain
				issue := person.InitialPasswordIssue{TenantID: cmd.TenantID.String(), MembershipID: m.ID().String(), By: actor.OperatorPersonID()}
				return joining.issue(ctx, joined.facts.persons, m.PersonID(), c.hash, issue, now)
			})
			switch {
			case errors.Is(err, membership.ErrNotFound):
				skipped = append(skipped, SkippedUser{MembershipID: c.m.ID(), Code: SkipNotFound})
			case err != nil:
				return err
			case code != "":
				skipped = append(skipped, SkippedUser{MembershipID: c.m.ID(), Code: code})
			case done != nil:
				activated = append(activated, *done)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return activated, skipped, nil
}
