package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/app/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ----- Several active companies (ADR 0079) -----------------------------------

// CompanyChoice is the answer to a right password of a person who may sign in to more than one
// company: a short-lived token ([jwt.CompanyChoiceTTL]) to exchange for a session in one of
// Companies ([ChooseCompanyHandler]). No session exists until then.
type CompanyChoice struct {
	Token     string
	ExpiresAt time.Time
	Companies []signin.Company
}

// CompanyChoiceRequiredError is the login's answer when the verified person may sign in to more
// than one company (Auth0's mfa_required shape): the attempt's count is cleared, no session is
// opened, and the person chooses with the token. Only ever returned after the password verified,
// so it tells someone who does not know the password nothing.
type CompanyChoiceRequiredError struct {
	Choice CompanyChoice
}

func (e *CompanyChoiceRequiredError) Error() string {
	return fmt.Sprintf("login: choose one of %d companies", len(e.Choice.Companies))
}

// ErrCompanyNotOffered refuses a choice of a membership the token did not offer.
var ErrCompanyNotOffered = errors.New("company choice: the company was not offered")

// ChooseCompanyCommand exchanges a company-choice token for a session in the chosen membership.
type ChooseCompanyCommand struct {
	Token        string
	MembershipID membership.ID
	DeviceLabel  string // the refresh family's label; the port derives one when the body has none
}

// ChooseCompanyHandler opens the session a company choice asked for (ADR 0079). The token must
// verify ([jwt.Issuer.VerifyCompanyChoice]); one attempt of the person's company_choice budget is
// spent once it does (an unverifiable token spends none); the membership must be one it offered.
// The session step first takes the person row (no key update: two choices of one person wait on
// each other instead of both holding the share lock and deadlocking on the session write), re-reads
// the person under a SHARE lock and refuses when their security stamp or the count of sessions they
// ever opened is no longer the token's ([signin.ErrCompanyChoiceExpired]: the password changed, a
// temporary one was issued, the account was switched off somewhere, they signed in since, or this
// token already opened a session, whatever sign-out followed: a choice is used once, review T4-6
// M1), when they may no longer sign in
// ([ErrAccountSuspended], [ErrTemporaryPasswordExpired]) or when the company's members may no
// longer sign in ([ErrTenantSuspended], [ErrTenantNotActive]); a membership no longer Active is
// [signin.ErrCompanyChoiceExpired]. Otherwise it is the login's session: one device at a time.
type ChooseCompanyHandler struct {
	opener   sessionOpener
	attempts AttemptLimiter
}

// NewChooseCompany builds the company-choice handler on the login's wiring (the same session
// step, issuer and clock). attempts is the per-person company_choice budget, shared with the
// companies listing (query.CompanyChoicesHandler); nil refuses every choice ([spendAttempt]).
func (h LoginHandler) NewChooseCompany(attempts AttemptLimiter) ChooseCompanyHandler {
	o := h.opener()
	o.op = "choose company"
	return ChooseCompanyHandler{opener: o, attempts: attempts}
}

// Handle opens the session in the chosen membership. See [ChooseCompanyHandler].
func (h ChooseCompanyHandler) Handle(ctx context.Context, cmd ChooseCompanyCommand) (LoginResult, error) {
	claims, err := h.opener.jwt.VerifyCompanyChoice(cmd.Token)
	if err != nil {
		return LoginResult{}, signin.ErrCompanyChoiceExpired
	}
	if err := spendAttempt(h.attempts, claims.Subject); err != nil {
		return LoginResult{}, err
	}
	if cmd.MembershipID.IsZero() || !slices.Contains(claims.Offered, cmd.MembershipID.String()) {
		return LoginResult{}, ErrCompanyNotOffered
	}
	who := person.ID(claims.Subject)
	opened := 0
	return h.opener.open(ctx, sessionStart{
		check: credentialCheck{
			person: who,
			before: func(ctx context.Context) error {
				if err := h.opener.lockPerson(ctx, who, signin.ErrCompanyChoiceExpired); err != nil {
					return err
				}
				var err error
				opened, err = h.opener.families.CountForPerson(ctx, who)
				if err != nil {
					return fmt.Errorf("%s: count sessions: %w", h.opener.op, err)
				}
				return nil
			},
			proof: func(cur *person.Person) error {
				if !claims.Current(cur.SecurityStamp().String(), opened) {
					return signin.ErrCompanyChoiceExpired
				}
				return nil
			},
			refused: signin.ErrCompanyChoiceExpired,
		},
		membership:  cmd.MembershipID,
		deviceLabel: cmd.DeviceLabel,
		reason:      refreshtoken.RevokeReasonSessionReplaced,
	})
}

// ----- Switch company (ADR 0079) ---------------------------------------------

// ErrSessionNotCurrent refuses a company switch asked from a session that is no longer the person's
// one current session, or with a security stamp that is no longer theirs (a sign-in elsewhere, a
// sign-out, a credential change since the access token was minted). Wire shape: 401 stale_token
// (the refresh that follows names why the session ended).
var ErrSessionNotCurrent = errors.New("switch company: the session is no longer current")

// ErrCompanyNotYours refuses a company switch to a membership that is not an Active one of the
// caller (another person's, one they left or were switched off from, one that does not exist).
var ErrCompanyNotYours = errors.New("switch company: the membership is not one of your active companies")

// ErrAlreadyCurrent refuses a company switch to the membership the session is already in (review
// T7 M5): nothing is spent, opened or ended. Wire shape: 422 validation_failed with
// errors.membership_id ["already_current"].
var ErrAlreadyCurrent = errors.New("switch company: the session is already in that company")

// SwitchCompanyCommand moves a signed-in person's one session to another company they are Active
// in. PersonID, Stamp, CurrentFamily and CurrentMembership are the access token's (sub,
// security_stamp, family_id, membership_id). The new session keeps the device label of the one it
// is switched from: a switch is the same device (behind the BFF the request's User-Agent is the
// server's).
type SwitchCompanyCommand struct {
	PersonID          person.ID
	Stamp             string
	CurrentFamily     refreshtoken.FamilyID
	CurrentMembership membership.ID
	MembershipID      membership.ID
}

// SwitchCompanyHandler opens a session in another company of the signed-in person (ADR 0079). The
// company the session is already in is refused first ([ErrAlreadyCurrent]); then one attempt of
// the person's company_choice budget is spent. The target must be an Active
// membership of the person ([ErrCompanyNotYours] otherwise, read before and again inside the
// session transaction), and its company's members must be allowed to sign in ([ErrTenantSuspended],
// [ErrTenantNotActive]). The session step takes the person row first (concurrent session steps of
// one person serialise), re-reads the person under a SHARE lock and refuses when the access token's
// stamp or session is no longer theirs ([ErrSessionNotCurrent]) or they may no longer sign in.
// Otherwise it is the login's session in the target company, and every other session of the person,
// the caller's own included, ends with reason company_switched (one device at a time).
type SwitchCompanyHandler struct {
	opener   sessionOpener
	attempts AttemptLimiter
}

// NewSwitchCompany builds the company-switch handler on the login's wiring. attempts is the
// per-person company_choice budget.
func (h LoginHandler) NewSwitchCompany(attempts AttemptLimiter) SwitchCompanyHandler {
	o := h.opener()
	o.op = "switch company"
	return SwitchCompanyHandler{opener: o, attempts: attempts}
}

// Handle opens the session in the membership asked for. See [SwitchCompanyHandler].
func (h SwitchCompanyHandler) Handle(ctx context.Context, cmd SwitchCompanyCommand) (LoginResult, error) {
	if cmd.PersonID.IsZero() || cmd.Stamp == "" || cmd.CurrentFamily == "" || cmd.CurrentMembership.IsZero() {
		return LoginResult{}, errors.New("switch company: person, stamp, session and membership required")
	}
	if id, err := membership.ParseID(string(cmd.MembershipID)); err == nil && id == cmd.CurrentMembership {
		return LoginResult{}, ErrAlreadyCurrent
	}
	if err := spendAttempt(h.attempts, cmd.PersonID.String()); err != nil {
		return LoginResult{}, err
	}
	if err := h.mine(ctx, cmd.PersonID, cmd.MembershipID); err != nil {
		return LoginResult{}, err
	}
	device, err := h.device(ctx, cmd.CurrentFamily)
	if err != nil {
		return LoginResult{}, err
	}
	return h.opener.open(ctx, sessionStart{
		check: credentialCheck{
			person: cmd.PersonID,
			before: func(ctx context.Context) error { return h.opener.lockPerson(ctx, cmd.PersonID, ErrSessionNotCurrent) },
			proof: func(cur *person.Person) error {
				if cur.SecurityStamp().String() != cmd.Stamp || cur.CurrentSession() != person.SessionID(cmd.CurrentFamily) {
					return ErrSessionNotCurrent
				}
				return nil
			},
			refused: ErrCompanyNotYours,
		},
		membership:  cmd.MembershipID,
		deviceLabel: device,
		reason:      refreshtoken.RevokeReasonCompanySwitched,
	})
}

// device is the label of the session the switch starts from. A session that is gone is no longer
// current ([ErrSessionNotCurrent]); the session transaction decides that again under the lock.
func (h SwitchCompanyHandler) device(ctx context.Context, id refreshtoken.FamilyID) (string, error) {
	f, err := h.opener.families.GetByID(ctx, id)
	switch {
	case errors.Is(err, refreshtoken.ErrNotFound):
		return "", ErrSessionNotCurrent
	case err != nil:
		return "", fmt.Errorf("%s: read the current session: %w", h.opener.op, err)
	}
	return f.DeviceLabel(), nil
}

// mine refuses, before the membership is loaded, an id that is not an Active membership of the
// person ([ErrCompanyNotYours]); the session transaction asks again ([sessionOpener.checkSessionTarget]).
func (h SwitchCompanyHandler) mine(ctx context.Context, who person.ID, id membership.ID) error {
	if _, err := membership.ParseID(string(id)); err != nil {
		return ErrCompanyNotYours
	}
	target, err := h.opener.authRouter.CheckSessionTarget(ctx, id)
	switch {
	case errors.Is(err, membership.ErrNotFound):
		return ErrCompanyNotYours
	case err != nil:
		return fmt.Errorf("%s: read membership: %w", h.opener.op, err)
	case target.PersonID != who || !target.MembershipActive:
		return ErrCompanyNotYours
	}
	return nil
}

// ----- The session step ------------------------------------------------------

// credentialCheck is how a session step re-reads the person, in its transaction, under a SHARE
// lock: before runs first (the login's clear of its attempt; nil for none), proof refuses a person
// whose credential is no longer the one the caller proved (the login: the stored hash is no
// longer the verified one; a choice: the security stamp moved), refused answers a person or
// membership that is gone.
type credentialCheck struct {
	person  person.ID
	before  func(ctx context.Context) error
	proof   func(cur *person.Person) error
	refused error
}

// sessionStart is one session to open: who (check), in which membership, on which device, and
// the reason the person's other sessions end with (one device at a time).
type sessionStart struct {
	check       credentialCheck
	membership  membership.ID
	deviceLabel string
	reason      string
}

// sessionOpener opens a session in a membership: the login's, a company choice's and (ADR 0079)
// a company switch's. It hydrates the membership, resolves its tenant, inserts the refresh family
// in one transaction that first re-reads the person under a SHARE lock and the membership and
// its tenant as they are NOW, ends the person's other sessions, and mints the access token from
// what that transaction read.
type sessionOpener struct {
	op         string // the error prefix: "login", "choose company", "switch company"
	authRouter AuthRouter
	families   refreshtoken.Repository
	tenants    tenant.Repository
	persons    person.Repository
	uow        pg.UnitOfWork
	resolver   *permissions.Resolver
	jwt        *jwt.Issuer
	now        func() time.Time
	// refreshTTL is the family's absolute lifetime, idleTTL one refresh token's (see LoginHandler).
	refreshTTL  time.Duration
	idleTTL     time.Duration
	newFamilyID func() refreshtoken.FamilyID
}

// open opens the session s asks for. See [sessionOpener] and [LoginHandler.Handle] steps 5-8.
func (o sessionOpener) open(ctx context.Context, s sessionStart) (LoginResult, error) {
	// Hydrate the membership (roles + overrides) and resolve the tenant.
	m, err := o.authRouter.LoadMembership(ctx, s.membership)
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: load membership: %w", o.op, err)
	}
	tn, err := o.tenants.GetByID(ctx, m.TenantID())
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: resolve tenant: %w", o.op, err)
	}

	// Mint refresh token + create family.
	mintPair, err := refreshmint.Mint()
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: mint refresh: %w", o.op, err)
	}
	family, err := refreshtoken.NewFamily(
		o.newFamilyID(),
		s.check.person,
		tn.ID(),
		s.deviceLabel,
		mintPair.Hash,
		idleLifetime(o.idleTTL, o.refreshTTL),
		o.now(),
	)
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: construct family: %w", o.op, err)
	}
	stamp, mustChange, err := o.insertSession(ctx, s, m.ID(), family)
	if err != nil {
		return LoginResult{}, err
	}

	// Resolve effective permissions + SuperUser flag for the Membership. The resolver's
	// role-by-IDs query runs under TxScopeTenant, so the tenant is bound here: the session
	// step is the entry point, no upstream middleware has bound it.
	ctx = tenancy.WithID(ctx, tenancy.ID(tn.ID().String()))
	authClaims, err := o.resolver.ResolveAuth(ctx, m)
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: resolve permissions: %w", o.op, err)
	}

	// Issue the JWT: PersonId as `sub`, per-Membership claims. IsPlatform is anchored to the
	// tenant slug (authn.PlatformTenantSlug), so a tenant named otherwise never gets it. The
	// stamp and the must-change flag are the ones read under the session insert's SHARE lock,
	// so the token matches the credential the family belongs to.
	access, err := o.jwt.Issue(jwt.IssueArgs{
		PersonID:      s.check.person.String(),
		TenantID:      tn.ID().String(),
		TenantSlug:    tn.Slug().String(),
		MembershipID:  m.ID().String(),
		SecurityStamp: stamp,
		IsPlatform:    tn.Slug().String() == tenant.PlatformSlug,
		IsSuperUser:   authClaims.IsSuperUser,
		Permissions:   claimPermissionNames(authClaims.Permissions, tn.Slug().String()),
		Rank:          rankClaim(authClaims.Rank),
		// The flag rides in the token (plan D8): authn answers 403
		// password_change_required on every non-allowlisted route until it clears.
		MustChangePassword: mustChange,
		FamilyID:           family.ID().String(),
	})
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: issue jwt: %w", o.op, err)
	}

	return LoginResult{
		AccessToken:          access,
		RefreshTokenPlain:    mintPair.Plaintext,
		AccessTokenExpiresAt: o.now().Add(jwt.AccessTokenTTL),
		PersonID:             s.check.person,
		TenantID:             tn.ID(),
		MembershipID:         m.ID(),
		MustChangePassword:   mustChange,
	}, nil
}

// insertSession inserts the family in a transaction that first re-reads the person under a SHARE
// lock ([sessionOpener.recheck], fix round 12, item 1). The caller proved the credential some
// milliseconds (a login: up to the gate's queue time; a choice: up to [jwt.CompanyChoiceTTL]) ago,
// in no transaction; a password change or reset that committed since has revoked the families it
// could see, and this one was not yet visible to it. Under the share lock the read waits for a
// change that is committing and sees its result: when the credential is no longer the proved one
// the session is refused (the check's proof) and no family row exists. A change that starts after
// this read waits for this transaction to commit, then lists and revokes the family. Either way
// no session survives a credential change.
//
// After the person read, in the same transaction, the membership and the tenant are re-read
// ([AuthRouter.CheckSessionTarget]): a membership switched off, left, moved or removed, or a
// tenant suspended, since they were resolved yields no session. That read takes NO lock (a plain
// SELECT), so the lock order is unchanged: authority commands take tenant advisory → membership →
// person; this transaction takes person (no key update for the login's clear, then share) then
// the NEW family row and only READS the membership, so there is no membership-after-person edge.
// A switch-off that commits after this read is caught by its own family revocation or, at the
// latest, by the next refresh, which re-checks the membership.
//
// Lock order here: person (no key update, then share) → the NEW family row. See
// sql/persons.sql. Returns the security stamp and must-change flag read under that lock.
func (o sessionOpener) insertSession(ctx context.Context, s sessionStart, membershipID membership.ID, family *refreshtoken.Family) (stamp string, mustChange bool, err error) {
	err = o.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		cur, err := o.recheck(ctx, s.check)
		if err != nil {
			return err
		}
		if err := o.checkSessionTarget(ctx, s.check.person, membershipID, family.TenantID(), s.check.refused); err != nil {
			return err
		}
		if err := o.families.Add(ctx, family); err != nil {
			return fmt.Errorf("%s: persist family: %w", o.op, err)
		}
		in := person.SessionCompany{TenantID: family.TenantID().String(), MembershipID: membershipID.String()}
		if err := o.replaceSession(ctx, s.check.person, family.ID(), in, s.reason); err != nil {
			return err
		}
		stamp, mustChange = cur.SecurityStamp().String(), cur.MustChangePassword()
		return nil
	})
	if err != nil {
		return "", false, refusalItself(err)
	}
	return stamp, mustChange, nil
}

// recheck runs, in the session transaction, the check's first step (the login's clear) and then
// re-reads the person under a SHARE lock: gone is the check's refusal, a credential no longer the
// proved one its proof's; with the credential still the proved one, a person who may no longer
// sign in answers [ErrAccountSuspended] (web contract A-2) and an admin's temporary password whose
// lifetime ended [ErrTemporaryPasswordExpired] (ADR 0078), the answers a right password gets at
// the front door.
func (o sessionOpener) recheck(ctx context.Context, c credentialCheck) (*person.Person, error) {
	if c.before != nil {
		if err := c.before(ctx); err != nil {
			return nil, err
		}
	}
	cur, err := o.persons.GetByIDForShare(ctx, c.person)
	if err != nil {
		if errors.Is(err, person.ErrNotFound) {
			return nil, c.refused
		}
		return nil, fmt.Errorf("%s: re-read person: %w", o.op, err)
	}
	if err := c.proof(cur); err != nil {
		return nil, err
	}
	if !cur.MaySignIn() {
		return nil, ErrAccountSuspended
	}
	if cur.TemporaryPasswordExpired(o.now()) {
		return nil, ErrTemporaryPasswordExpired
	}
	return cur, nil
}

// lockPerson takes the person row (FOR NO KEY UPDATE, no write) as the first step of a session
// transaction whose check has no write of its own to take it (a company choice, a company switch;
// the login's clear takes it already): concurrent session steps of one person serialise on it, and
// the one that waited reads what the first committed (its session, its family: every family is
// inserted under this lock). A person who is gone is refused.
func (o sessionOpener) lockPerson(ctx context.Context, id person.ID, refused error) error {
	err := o.persons.UpdateByID(ctx, id, func(*person.Person) (bool, error) { return false, nil })
	switch {
	case errors.Is(err, person.ErrNotFound):
		return refused
	case err != nil:
		return fmt.Errorf("%s: lock the person: %w", o.op, err)
	}
	return nil
}

// refusalItself leaves a sign-in refusal as itself (countdown or lock end intact), never wrapped
// by the transaction, so it reads exactly like the front door's.
func refusalItself(err error) error {
	var invalid *invalidCredentialsError
	var locked *lockedError
	switch {
	case errors.As(err, &invalid):
		return invalid
	case errors.As(err, &locked):
		return locked
	}
	return err
}

// replaceSession makes the new family the person's one session and ends every other one (owner
// decision 2026-11-29: "1 person can login from 1 device at a time only. If he tries to sign in
// from other device sign out from other one."), with reason (session_replaced for a sign-in). In
// the session transaction, after the family insert: the person row (NO KEY UPDATE) records the
// session, which evicts the cached session guard after the commit, so every access token of the
// other sessions answers 401 session_replaced on its very next request; then their refresh
// families are revoked (one outbox event and audit row each). Lock order person → family rows, as
// the credential changes take them. Two sign-ins of one person serialise on the person row, so
// the one that commits last is the one session left: the last sign-in wins, deterministically.
// The session names the company it opens in (in), so the person's other companies are told.
func (o sessionOpener) replaceSession(ctx context.Context, id person.ID, session refreshtoken.FamilyID, in person.SessionCompany, reason string) error {
	now := o.now()
	if err := o.persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		if err := p.StartSession(person.SessionID(session), in, now); err != nil {
			return false, err
		}
		return true, nil
	}); err != nil {
		return fmt.Errorf("%s: start session: %w", o.op, err)
	}
	if err := revokeFamilies(ctx, o.families, id, session, reason, now); err != nil {
		return fmt.Errorf("%s: end the other sessions: %w", o.op, err)
	}
	return nil
}

// checkSessionTarget re-reads the membership and its tenant inside the session transaction (no
// lock): refused when the membership is gone, not Active, another person's or moved; the
// tenant's status by name when its members may not sign in. The credential was proved (and is
// still the stored one), so naming the status reveals nothing to someone who does not know it.
// An unknown (never persisted) status stays the ordinary refusal.
func (o sessionOpener) checkSessionTarget(ctx context.Context, id person.ID, membershipID membership.ID, tenantID tenant.ID, refused error) error {
	target, err := o.authRouter.CheckSessionTarget(ctx, membershipID)
	if err != nil {
		if errors.Is(err, membership.ErrNotFound) {
			return refused
		}
		return fmt.Errorf("%s: re-read membership: %w", o.op, err)
	}
	if !target.MembershipActive || target.PersonID != id || target.TenantID != tenantID {
		return refused
	}
	if target.TenantStatus.MembersMaySignIn() {
		return nil
	}
	switch target.TenantStatus {
	case tenant.StatusSuspended:
		return ErrTenantSuspended
	case tenant.StatusPending:
		return ErrTenantNotActive
	default:
		return refused
	}
}
