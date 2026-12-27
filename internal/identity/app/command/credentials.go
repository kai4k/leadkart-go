package command

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// Admin-managed sign-in (ADR 0078): LeadKart sends no email, so an admin changes a
// member's email or resets their password, and approves a member's own email-change
// request. A login is (company, email) (ADR 0079 amendment, 2026-12-09): each membership has
// its own password and stamp, so a company admin acts on their own company's login only, and
// never touches the person's login in another company. Owners and super-admin members are
// LeadKart staff's, through the platform surface.

// ErrCredentialsMemberInactive means the member is not active in the company, so the company
// does not change their sign-in. Wire: 409 user_inactive.
var ErrCredentialsMemberInactive = errors.New("credentials: the member is not active in this company")

// ErrEmailTaken means another person signs in with the address in this company, or the move to
// it cannot be made: the address's person is current in a company (owner, 2026-12-10: when two
// companies approve the same new address, the second change is refused). Wire: 409 email_taken.
var ErrEmailTaken = errors.New("credentials: the email is already in use")

// Revocation reasons of the refresh families a credential change ends.
const (
	revokeReasonEmailChanged  = "email_changed"
	revokeReasonPasswordReset = "password_reset"
)

// credentialStore is what every credential change writes through: the persons, the
// memberships (an email change moves one), the logins, the refresh families, and the pending
// email-change request a direct edit cancels.
type credentialStore struct {
	persons     person.Repository
	memberships membership.Repository
	// mover writes the membership an email change moves, through the authority writer joined to
	// the caller's transaction (ADR 0069: every membership write goes through it).
	mover       authorityWriter
	logins      login.Repository
	families    refreshtoken.Repository
	requests    emailchange.Repository
	newPersonID func() person.ID
	newStamp    func() person.SecurityStamp
	taken       metric.Int64Counter // nil when the meter refused it
}

// newCredentialStore builds the store and its email_taken counter (review ACR-I1: a
// rising count is someone probing which addresses sign in).
func newCredentialStore(persons person.Repository, logins login.Repository, families refreshtoken.Repository, requests emailchange.Repository, newStamp func() person.SecurityStamp) credentialStore {
	if newStamp == nil {
		panic("command: newCredentialStore newStamp required")
	}
	taken, err := otel.Meter("leadkart/identity").Int64Counter("leadkart.identity.email_taken_refusals",
		metric.WithDescription("Email changes and email-change requests refused because another person signs in with the address."))
	if err != nil {
		taken = nil
	}
	return credentialStore{persons: persons, logins: logins, families: families, requests: requests, newStamp: newStamp, taken: taken}
}

// moving is the store able to move a membership to another person (an email change inside a
// company): the authority writer of the command (its memberships), joined to the caller's
// transaction, and the id factory of a person it creates.
func (s credentialStore) moving(w authorityWriter, newPersonID func() person.ID) credentialStore {
	w.uow = joiningUnitOfWork{w.uow}
	s.memberships, s.mover, s.newPersonID = w.facts.memberships, w, newPersonID
	return s
}

// moveEmail is an email change of membership m inside its company (ADR 0079 amendment, goal 5):
// m moves to the person who has addr, created (with m's person's name) when there is none, and
// its login moves with it; the person's other memberships keep the old address. In the caller's
// transaction, which holds the tenant's authority lock, m and m's person: the address of
// LeadKart staff is refused ([ErrStaffEmail]) unless m is LeadKart's own; an address whose
// person is current in any company is [ErrEmailTaken] (fix round 1, I3: a move never joins a
// person someone else signs in as; joining a person stays the invite's and the import's); the
// login's stamp rotates; the old person's session in m's company and every family of theirs there
// end. staff is LeadKart's own tenant (zero when unknown).
//
// Lock order: the tenant's authority lock, m's person, then the address's person. Each caller
// runs [credentialStore.precheckMove] before its transaction, so the address's person is locked
// only when it was current nowhere; the person of a moved membership is always current, so two
// moves do not wait on each other's persons in opposite order. A deadlock the database still finds
// (a person made current between the precheck and the lock) answers 409 write_conflict (the ports
// map pg 40P01), which the client retries.
func (s credentialStore) moveEmail(ctx context.Context, m *membership.Membership, addr email.Address, how membership.EmailMove, staff tenancy.ID, now time.Time) error {
	if s.memberships == nil || s.newPersonID == nil {
		return errors.New("credentials: the store cannot move memberships")
	}
	from, err := s.persons.GetByID(ctx, m.PersonID())
	if err != nil {
		return fmt.Errorf("credentials: read the member: %w", err)
	}
	if from.Email().Equal(addr) {
		return person.ErrSameEmail // the address is already theirs (422 email_same)
	}
	to, err := s.moveTarget(ctx, m, from, addr, staff, now)
	if err != nil {
		return err
	}
	how.OldEmail, how.NewEmail = from.Email().String(), addr.String()
	// The caller decided the change under the tenant authority lock; the move is written through
	// the writer (the lock taken again, re-entrant, in the same transaction) with the zero actor,
	// which decides nothing.
	err = s.mover.updateMember(ctx, m.TenantID(), m.ID(), authority.Actor{}, now,
		func(_ context.Context, _ authority.Actor, cur *membership.Membership, _ authority.Member) error {
			return cur.MoveToPerson(to, how, now)
		})
	switch {
	case errors.Is(err, membership.ErrAlreadyMember):
		s.countTaken(ctx)
		return ErrEmailTaken
	case err != nil:
		return fmt.Errorf("credentials: move the membership: %w", err)
	}
	owner := login.Owner{MembershipID: m.ID(), PersonID: to, TenantID: m.TenantID()}
	if err := s.logins.UpdateByID(ctx, owner, func(l *login.Login) (bool, error) {
		return true, l.RotateSecurityStamp(revokeReasonEmailChanged, s.newStamp(), now)
	}); err != nil {
		return fmt.Errorf("credentials: rotate the login: %w", err)
	}
	// The old person's session in m's company is the moved login's: it ends (and the person row's
	// write evicts their cached session guard).
	if err := s.persons.UpdateByID(ctx, from.ID(), func(p *person.Person) (bool, error) {
		return p.EndSessionIn(m.TenantID(), now), nil
	}); err != nil {
		return fmt.Errorf("credentials: end the old session: %w", err)
	}
	return revokeTenantFamilies(ctx, s.families, from.ID(), m.TenantID(), revokeReasonEmailChanged, now)
}

// moveTarget is the person m moves to: the one who has addr when they are current nowhere (not
// LeadKart staff), else a new person with from's name. A holder current in any company is
// [ErrEmailTaken], decided under the holder's lock.
func (s credentialStore) moveTarget(ctx context.Context, m *membership.Membership, from *person.Person, addr email.Address, staff tenancy.ID, now time.Time) (person.ID, error) {
	holder, err := s.persons.GetByEmail(ctx, addr)
	switch {
	case errors.Is(err, person.ErrNotFound):
		p, err := person.New(s.newPersonID(), addr, from.FirstName(), from.LastName(), now)
		if err != nil {
			return "", fmt.Errorf("credentials: construct the person: %w", err)
		}
		if err := s.persons.Add(ctx, p); err != nil {
			if errors.Is(err, person.ErrEmailTaken) {
				// Created by a racing write: another company's move (or a join) now holds the address.
				s.countTaken(ctx)
				return "", ErrEmailTaken
			}
			return "", fmt.Errorf("credentials: add the person: %w", err)
		}
		return p.ID(), nil
	case err != nil:
		return "", fmt.Errorf("credentials: look up email: %w", err)
	}
	// The holder's row is locked and their companies read on this transaction, as a join of them
	// does ([lockReturning]): a join of the holder to m's company and this move serialise.
	back, err := lockReturning(ctx, s.persons, s.memberships, holder.ID(), addr)
	switch {
	case errors.Is(err, errJoiningPersonChanged):
		return "", ErrPersonMembershipsChanging // the holder moved off the address: retry
	case err != nil:
		return "", fmt.Errorf("credentials: %w", err)
	}
	if err := s.refuseCurrent(ctx, m.TenantID(), staff, back.current); err != nil {
		return "", err
	}
	return holder.ID(), nil
}

// precheckMove is the move's refusal read before its transaction, on connections of its own (no
// lock is held yet): a move in tenantID of self's membership onto addr whose person is current in
// any company is refused here, as under the lock, so the move's transaction never locks a current
// person it would refuse (the lock order of [credentialStore.moveEmail]).
func (s credentialStore) precheckMove(ctx context.Context, tenantID tenancy.ID, self person.ID, addr email.Address, staff tenancy.ID) error {
	holder, err := s.persons.GetByEmail(ctx, addr)
	switch {
	case errors.Is(err, person.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("credentials: look up email: %w", err)
	case holder.ID() == self:
		return nil // the move itself answers email_same
	}
	all, err := s.memberships.ListAllForPerson(ctx, holder.ID())
	if err != nil {
		return fmt.Errorf("credentials: read the address's companies: %w", err)
	}
	refs := make([]membership.Ref, 0, len(all))
	for _, m := range all {
		if m.Status().IsCurrent() {
			refs = append(refs, membership.Ref{ID: m.ID(), TenantID: m.TenantID(), Status: m.Status()})
		}
	}
	return s.refuseCurrent(ctx, tenantID, staff, refs)
}

// refuseCurrent refuses a move in tenantID onto a person current in refs: LeadKart staff's
// address ([ErrStaffEmail], unless tenantID is LeadKart's own), else any current company
// ([ErrEmailTaken]).
func (s credentialStore) refuseCurrent(ctx context.Context, tenantID, staff tenancy.ID, refs []membership.Ref) error {
	if err := refuseStaff(tenantID, staff, refs); err != nil {
		return err
	}
	if len(refs) > 0 {
		s.countTaken(ctx)
		return ErrEmailTaken
	}
	return nil
}

func (s credentialStore) countTaken(ctx context.Context) {
	if s.taken != nil {
		s.taken.Add(ctx, 1)
	}
}

// renameEmail is the staff email edit of person id (the platform surface): the person's address
// changes in every company, so every login of theirs rotates its stamp and every refresh family
// ends, all in the caller's transaction. [ErrEmailTaken] when another person holds the address,
// now or by a racing write (the unique index).
func (s credentialStore) renameEmail(ctx context.Context, id person.ID, addr email.Address, how person.EmailChange, current []*membership.Membership, now time.Time) error {
	if err := s.refuseTaken(ctx, id, addr); err != nil {
		return err
	}
	err := s.persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		return true, p.ChangeEmail(addr, how, now)
	})
	switch {
	case errors.Is(err, person.ErrEmailTaken):
		return ErrEmailTaken
	case errors.Is(err, person.ErrNotFound):
		return ErrPersonNotFound
	case err != nil:
		return err
	}
	for _, m := range current {
		if err := s.logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
			return true, l.RotateSecurityStamp(revokeReasonEmailChanged, s.newStamp(), now)
		}); err != nil {
			return fmt.Errorf("credentials: rotate a login: %w", err)
		}
	}
	return revokeFamilies(ctx, s.families, id, "", revokeReasonEmailChanged, now)
}

// refuseTaken answers [ErrEmailTaken] when a person other than id signs in with addr.
func (s credentialStore) refuseTaken(ctx context.Context, id person.ID, addr email.Address) error {
	holder, err := s.persons.GetByEmail(ctx, addr)
	switch {
	case errors.Is(err, person.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("credentials: look up email: %w", err)
	case holder.ID() != id:
		s.countTaken(ctx)
		return ErrEmailTaken
	}
	return nil
}

// refuseMemberOf answers [ErrEmailTaken] when a person other than id who has addr is a member of
// tenantID (any status: the move to them would clash there). A person with addr in other companies
// only is no clash (ADR 0079 amendment).
func (s credentialStore) refuseMemberOf(ctx context.Context, tenantID tenancy.ID, id person.ID, addr email.Address) error {
	holder, err := s.persons.GetByEmail(ctx, addr)
	switch {
	case errors.Is(err, person.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("credentials: look up email: %w", err)
	case holder.ID() == id:
		return nil
	}
	all, err := s.memberships.ListAllForPerson(ctx, holder.ID())
	if err != nil {
		return fmt.Errorf("credentials: read the address's companies: %w", err)
	}
	if slices.ContainsFunc(all, func(m *membership.Membership) bool { return m.TenantID() == tenantID }) {
		s.countTaken(ctx)
		return ErrEmailTaken
	}
	return nil
}

// cancelPending cancels the person's pending email-change request in the scope (an admin
// changed the email directly), if there is one.
func (s credentialStore) cancelPending(ctx context.Context, tenantID tenancy.ID, id person.ID, by memberid.ID, now time.Time) error {
	pending, err := s.requests.GetPendingForPerson(ctx, tenantID, id)
	if errors.Is(err, emailchange.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("credentials: pending request: %w", err)
	}
	return s.requests.UpdateByID(ctx, pending.TenantID(), pending.ID(), func(r *emailchange.Request) (bool, error) {
		return true, r.Cancel(emailchange.CancelEmailChanged, by, now)
	})
}

// applyPassword replaces the login of membership m with the temporary password's hash (rotating
// its stamp, forcing a change at the next sign-in, living until expiresAt, and clearing that
// login's failed-attempt counter and lock: the member could not use the password otherwise) and
// ends the person's refresh families in m's company. The person's logins, locks and sessions in
// other companies are untouched (ADR 0079 amendment, goal 4; fix round 1, I4).
func (s credentialStore) applyPassword(ctx context.Context, m *membership.Membership, hash person.PasswordHash, by person.ID, expiresAt, now time.Time) error {
	err := s.logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ResetPasswordByAdmin(hash, s.newStamp(), by, expiresAt, now)
	})
	if errors.Is(err, login.ErrNotFound) {
		return ErrPersonNotFound
	}
	if err != nil {
		return err
	}
	return revokeTenantFamilies(ctx, s.families, m.PersonID(), m.TenantID(), revokeReasonPasswordReset, now)
}

// staffScope is a staff credential change (ADR 0078, the platform surface): decide lets
// the policy decide on the operator and on whether the target is LeadKart staff themself
// (an active member of the platform tenant), and answers the person's CURRENT memberships
// (read with a connection of their own, before any transaction, so a refused operator spends
// nothing); run then applies the change through the person change guard
// ([PersonChangeGuard.RunStaffCredentialChange]): in ONE platform-scope transaction (the
// person row, their families and any company's request row), once the person row is held
// and the current memberships read through that transaction are the ones the staff rule
// decided on; otherwise the rule decides again (re-review OOS-2), so a target made staff
// since the first read is never changed by a non-super operator.
type staffScope struct {
	memberships membership.Repository
	guard       PersonChangeGuard
}

func (s staffScope) decide(ctx context.Context, actor authority.Actor, id person.ID) ([]*membership.Membership, error) {
	if err := actor.MayManageCredentialsAsStaff(id, false); err != nil {
		return nil, err // refused whoever the target is: nothing is read
	}
	all, err := s.memberships.ListAllForPerson(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("credentials: list memberships: %w", err)
	}
	var current []*membership.Membership
	for _, m := range all {
		if m.Status().IsCurrent() {
			current = append(current, m)
		}
	}
	if err := staffRule(actor, id)(current); err != nil {
		return nil, err
	}
	return current, nil
}

// run applies change to person id under the guard, the staff rule deciding again on the
// current memberships the guard holds, which change receives: what it writes to them never
// comes from decide's earlier read.
func (s staffScope) run(ctx context.Context, actor authority.Actor, id person.ID, change func(ctx context.Context, held []*membership.Membership) error) error {
	return s.runReferencing(ctx, actor, "", id, change)
}

// runReferencing is run for a change that writes operator's id beside the target's row (a foreign
// key to their person): the guard locks the two in order.
func (s staffScope) runReferencing(ctx context.Context, actor authority.Actor, operator, id person.ID, change func(ctx context.Context, held []*membership.Membership) error) error {
	err := s.guard.RunStaffCredentialChange(ctx, id, operator, staffRule(actor, id), change)
	if errors.Is(err, person.ErrNotFound) {
		return ErrPersonNotFound
	}
	return err
}

// staffRule is [authority.Actor.MayManageCredentialsAsStaff] on person id's current
// memberships: an Active one in the platform tenant makes the target LeadKart staff.
func staffRule(actor authority.Actor, id person.ID) func(current []*membership.Membership) error {
	platform := staffTenantOf(actor)
	return func(current []*membership.Membership) error {
		isStaff := slices.ContainsFunc(current, func(m *membership.Membership) bool {
			return m.TenantID() == platform && m.Status() == membership.StatusActive
		})
		return actor.MayManageCredentialsAsStaff(id, isStaff)
	}
}

// staffTenantOf is LeadKart's own tenant as the actor knows it.
func staffTenantOf(actor authority.Actor) tenancy.ID {
	if platform := actor.PlatformTenantID(); !platform.IsZero() {
		return platform
	}
	return actor.TenantID()
}

// ----- Temporary password ------------------------------------------------------

// temporaryPasswordAlphabets are the four classes a temporary password always carries,
// without the characters people misread when it is read out on a call (0 O o 1 l I | `)
// and without the chat markup characters (* _ ~ `): pasted into WhatsApp, a pair of them
// turns text bold, italic or struck through and the characters vanish (review ACR-M6).
var temporaryPasswordAlphabets = [...]string{
	"ABCDEFGHJKLMNPQRSTUVWXYZ",
	"abcdefghijkmnpqrstuvwxyz",
	"23456789",
	"!@#$%&?=+-",
}

// minTemporaryPasswordLength is the shortest temporary password: twelve characters drawn
// from all 66 and one from each class, about 88 bits.
const minTemporaryPasswordLength = 16

// newTemporaryPassword returns a crypto/rand password of max(16, minLength) characters with
// at least one of each class, so it meets every policy a tenant can set. The first character is
// always a letter or digit.
func newTemporaryPassword(minLength int) (string, error) {
	n := max(minTemporaryPasswordLength, minLength)
	all := strings.Join(temporaryPasswordAlphabets[:], "")
	out := make([]byte, n)
	for i := range out {
		from := all
		if i < len(temporaryPasswordAlphabets) {
			from = temporaryPasswordAlphabets[i] // one of each class first
		}
		c, err := randomIndex(len(from))
		if err != nil {
			return "", err
		}
		out[i] = from[c]
	}
	// Shuffle so the classes do not sit at fixed places (Fisher-Yates).
	for i := len(out) - 1; i > 0; i-- {
		j, err := randomIndex(i + 1)
		if err != nil {
			return "", err
		}
		out[i], out[j] = out[j], out[i]
	}
	// The first character is a letter or digit: a spreadsheet reads a leading = + - @ as a
	// formula, and the web's one-time CSV would have to prefix (and so corrupt) the password.
	// Three of the four classes are alphanumeric, so one always exists to swap in.
	if !isAlphanumeric(out[0]) {
		k := slices.IndexFunc(out, isAlphanumeric)
		out[0], out[k] = out[k], out[0]
	}
	return string(out), nil
}

func isAlphanumeric(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func randomIndex(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, fmt.Errorf("credentials: random: %w", err)
	}
	return int(v.Int64()), nil
}
