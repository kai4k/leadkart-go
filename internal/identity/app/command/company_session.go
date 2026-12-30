package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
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
	MembershipID memberid.ID
	DeviceLabel  string // the refresh family's label; the port derives one when the body has none
	// DeviceToken is the one the browser holds, empty for none: a full sign-in answers it renewed.
	DeviceToken DeviceToken
}

// ChooseCompanyHandler opens the session a company choice asked for (ADR 0079). The token must
// verify ([jwt.Issuer.VerifyCompanyChoice]); one attempt of the person's company_choice budget is
// spent once it does (an unverifiable token spends none); the membership must be one it offered.
// The session step first takes the person row (no key update: two choices of one person wait on
// each other instead of both holding the share lock and deadlocking on the session write), re-reads
// the person and each offered login under a SHARE lock and refuses when the offered logins' stamps
// (one fingerprint, [signin.Fingerprint]) or the count of sessions the person ever opened is no
// longer the token's ([signin.ErrCompanyChoiceExpired]: a password changed, a temporary one was
// issued, a membership was switched off, they signed in since, or this token already opened a
// session, whatever sign-out followed: a choice is used once, review T4-6 M1), when they may no
// longer sign in
// ([ErrAccountSuspended], [ErrTemporaryPasswordExpired]) or when the company's members may no
// longer sign in ([ErrTenantSuspended], [ErrTenantNotActive]); a membership no longer Active is
// [signin.ErrCompanyChoiceExpired]. Otherwise it is the login's session: one device per login, and
// the session remembers every offered membership as proven (ADR 0079 amendment): the switch may
// move among them only.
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
				// The offered logins are re-read in company-name order below, the trust's in membership
				// order: take them all in membership order first (N1).
				if err := h.opener.lockLogins(ctx, membershipIDsOf(claims.Offered)); err != nil {
					return err
				}
				var err error
				opened, err = h.opener.families.CountForPerson(ctx, who)
				if err != nil {
					return fmt.Errorf("%s: count sessions: %w", h.opener.op, err)
				}
				return nil
			},
			proof: func(ctx context.Context, _ *person.Person, _ *login.Login) ([]refreshtoken.Proof, error) {
				proven := make([]refreshtoken.Proof, 0, len(claims.Offered))
				for _, id := range claims.Offered {
					l, err := h.opener.recheckLogin(ctx, memberid.ID(id), signin.ErrCompanyChoiceExpired)
					if err != nil {
						return nil, err
					}
					proven = append(proven, refreshtoken.Proof{MembershipID: id, Stamp: l.SecurityStamp().String()})
				}
				if !claims.Current(signin.Fingerprint(proven), opened) {
					return nil, signin.ErrCompanyChoiceExpired
				}
				return proven, nil
			},
			refused: signin.ErrCompanyChoiceExpired,
		},
		membership:  cmd.MembershipID,
		deviceLabel: cmd.DeviceLabel,
		mfaAt:       unixTime(claims.MfaAt),
		device:      &deviceGrant{presented: cmd.DeviceToken, proven: membershipIDsOf(claims.Offered)},
	})
}

// ----- Switch company (ADR 0079) ---------------------------------------------

// ErrSessionNotCurrent refuses a company switch asked from a session that is no longer the current
// session of its company, or with a security stamp that is no longer theirs (a sign-in elsewhere, a
// sign-out, a credential change since the access token was minted). Wire shape: 401 stale_token
// (the refresh that follows names why the session ended).
var ErrSessionNotCurrent = errors.New("switch company: the session is no longer current")

// ErrCompanyNotYours refuses a company switch to a membership that is not an Active one of the
// caller (another person's, one they left or were switched off from, one that does not exist), or
// one whose login the sign-in that opened the session did not prove (ADR 0079 amendment: a login
// is (company, email); the password proved only the companies it matched), or whose login's
// stamp moved since (a password reset, a role change: a fresh sign-in proves it again).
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
	CurrentMembership memberid.ID
	MembershipID      memberid.ID
}

// SwitchCompanyHandler opens a session in another company of the signed-in person (ADR 0079). The
// company the session is already in is refused first ([ErrAlreadyCurrent]); then one attempt of
// the person's company_choice budget is spent. The target must be an Active
// membership of the person that the session's sign-in proved, its login's stamp unchanged since
// ([ErrCompanyNotYours] otherwise, read before and again inside the session transaction), and its
// company's members must be allowed to sign in ([ErrTenantSuspended], [ErrTenantNotActive]). The
// session step takes the person row first (concurrent session steps of one person serialise),
// re-reads the person, the current session's login and the target's under a SHARE lock and
// refuses when the access token's stamp or session is no longer theirs ([ErrSessionNotCurrent])
// or they may no longer sign in. The new session keeps the proven set of the one it replaces.
// Otherwise it is the login's session in the target company: the caller's own session ends with
// reason company_switched (the device moved), the target login's other sessions with
// session_replaced (one device per login), and the person's sessions in other companies stay.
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
	current, err := h.current(ctx, cmd.CurrentFamily)
	if err != nil {
		return LoginResult{}, err
	}
	if err := h.mine(ctx, cmd.PersonID, cmd.MembershipID, current); err != nil {
		return LoginResult{}, err
	}
	return h.opener.open(ctx, sessionStart{
		check: credentialCheck{
			person: cmd.PersonID,
			before: func(ctx context.Context) error { return h.opener.lockPerson(ctx, cmd.PersonID, ErrSessionNotCurrent) },
			proof: func(ctx context.Context, cur *person.Person, target *login.Login) ([]refreshtoken.Proof, error) {
				if !cur.HoldsSession(person.SessionID(cmd.CurrentFamily)) {
					return nil, ErrSessionNotCurrent
				}
				from, err := h.opener.recheckLogin(ctx, cmd.CurrentMembership, ErrSessionNotCurrent)
				if err != nil {
					return nil, err
				}
				if from.SecurityStamp().String() != cmd.Stamp {
					return nil, ErrSessionNotCurrent
				}
				// The person row is locked and the family was the current session under it: its
				// proven set is the one the sign-in wrote, never changed since.
				if !current.Proves(target.MembershipID().String(), target.SecurityStamp().String()) {
					return nil, ErrCompanyNotYours
				}
				// The company switched away from is proven by the live session itself, at its
				// login's stamp now (review T15 M3: a role change there since the sign-in rotated it,
				// and a switch back must still open).
				return reproved(current.Proven(), cmd.CurrentMembership, from.SecurityStamp().String()), nil
			},
			refused: ErrCompanyNotYours,
		},
		membership:  cmd.MembershipID,
		deviceLabel: current.DeviceLabel(),
		from:        cmd.CurrentFamily,
		signedInAt:  current.SignedInAt(),
		mfaAt:       current.MfaAt(),
		stepUpAt:    current.StepUpAt(),
	})
}

// current is the session the switch starts from: its device label and proven set. A session that
// is gone is no longer current ([ErrSessionNotCurrent]); the session transaction decides that
// again under the lock.
func (h SwitchCompanyHandler) current(ctx context.Context, id refreshtoken.FamilyID) (*refreshtoken.Family, error) {
	f, err := h.opener.families.GetByID(ctx, id)
	switch {
	case errors.Is(err, refreshtoken.ErrNotFound):
		return nil, ErrSessionNotCurrent
	case err != nil:
		return nil, fmt.Errorf("%s: read the current session: %w", h.opener.op, err)
	}
	return f, nil
}

// mine refuses, before the membership is loaded, an id that is not an Active membership of the
// person or that the current session's sign-in did not prove ([ErrCompanyNotYours]); the session
// transaction asks again ([sessionOpener.checkSessionTarget], the proof's stamp check).
func (h SwitchCompanyHandler) mine(ctx context.Context, who person.ID, id memberid.ID, current *refreshtoken.Family) error {
	if _, err := membership.ParseID(string(id)); err != nil {
		return ErrCompanyNotYours
	}
	if !slices.ContainsFunc(current.Proven(), func(p refreshtoken.Proof) bool { return p.MembershipID == id.String() }) {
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

// credentialCheck is how a session step re-reads the person and the target membership's login, in
// its transaction, under a SHARE lock: before runs first (the login's clear of its attempt; nil
// for none), proof refuses a credential that is no longer the one the caller proved (the login:
// the stored hash is no longer the verified one; a choice: an offered login's stamp moved; a
// switch: the session or its login's stamp moved, or the target was not proved) and answers the
// proven set the new session remembers; refused answers a person, membership or login that is
// gone.
type credentialCheck struct {
	person  person.ID
	before  func(ctx context.Context) error
	proof   func(ctx context.Context, cur *person.Person, target *login.Login) ([]refreshtoken.Proof, error)
	refused error
}

// sessionStart is one session to open: who (check), in which membership, on which device, and
// (a switch) the session it moves the device from, which ends with reason company_switched. The
// person's other sessions in the same company end with session_replaced (one device per login).
type sessionStart struct {
	check       credentialCheck
	membership  memberid.ID
	deviceLabel string
	from        refreshtoken.FamilyID
	// signedInAt is the sign-in the session continues (a switch); zero: this session is the sign-in.
	signedInAt time.Time
	// mfaAt is when the sign-in gave its second factor (zero: none): the family's mfa_at, the token's amr.
	mfaAt time.Time
	// stepUpAt is the step-up the new session keeps (a switch keeps the one it moves from).
	stepUpAt time.Time
	// device is set by a full sign-in: the session answers the browser's device token (the presented one
	// renewed when it is valid for the person's address, else a new one). nil for a company switch, which is no
	// sign-in.
	device *deviceGrant
}

// sessionRead is what the session transaction read under its locks: the new family and the
// target login's authority, stamp and must-change flag, which the access token carries.
type sessionRead struct {
	family     *refreshtoken.Family
	stamp      string
	mustChange bool
	claims     permissions.AuthClaims
	// email is the person's address as the session step read it, the one a device token is bound to.
	email email.Address
	// deviceID is the browser a full sign-in answers a token for (set when the start carries a device grant).
	deviceID jwt.DeviceID
}

// sessionOpener opens a session in a membership: the login's, a company choice's and (ADR 0079)
// a company switch's. It hydrates the membership, resolves its tenant, inserts the refresh family
// in one transaction that first re-reads the person under a SHARE lock and the membership and
// its tenant as they are NOW, ends the person's other sessions, and mints the access token from
// what that transaction read.
type sessionOpener struct {
	op         string // the error prefix: "login", "choose company", "switch company"
	authRouter AuthRouter
	logins     login.Repository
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
	newTokenID  func() refreshtoken.TokenID
	// devices are the known browsers' trust and counters (nil: none, tests only).
	devices login.DeviceCountProvider
}

// open opens the session s asks for. See [sessionOpener] and [LoginHandler.Handle] steps 5-8.
func (o sessionOpener) open(ctx context.Context, s sessionStart) (LoginResult, error) {
	// Only the company here: the membership's authority is read in the session transaction.
	target, err := o.authRouter.CheckSessionTarget(ctx, s.membership)
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: load membership: %w", o.op, err)
	}
	tn, err := o.tenants.GetByID(ctx, target.TenantID)
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: resolve tenant: %w", o.op, err)
	}

	// Mint refresh token; the family is built in the session transaction, with the proven set
	// its check read.
	mintPair, err := refreshmint.Mint()
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: mint refresh: %w", o.op, err)
	}
	read, err := o.insertSession(ctx, s, tn.ID(), mintPair.Hash)
	if err != nil {
		return LoginResult{}, err
	}
	family, stamp, mustChange := read.family, read.stamp, read.mustChange

	// Issue the JWT: PersonId as `sub`, per-Membership claims. IsPlatform is anchored to the
	// tenant slug (authn.PlatformTenantSlug), so a tenant named otherwise never gets it. The
	// permissions, the stamp and the must-change flag are the ones read under the session
	// insert's SHARE lock, so the token matches one state of the login.
	access, err := o.jwt.Issue(jwt.IssueArgs{
		PersonID:      s.check.person.String(),
		TenantID:      tn.ID().String(),
		TenantSlug:    tn.Slug().String(),
		MembershipID:  s.membership.String(),
		SecurityStamp: stamp,
		IsPlatform:    tn.Slug().String() == tenancy.PlatformSlug,
		IsSuperUser:   read.claims.IsSuperUser,
		Permissions:   permission.ClaimNames(read.claims.Permissions, tn.Slug().String()),
		Rank:          rankClaim(read.claims.Rank),
		// The flag rides in the token (plan D8): authn answers 403
		// password_change_required on every non-allowlisted route until it clears.
		MustChangePassword: mustChange,
		FamilyID:           family.ID().String(),
		Amr:                jwt.AmrOf(family.MfaAt()),
		StepUpAt:           family.StepUpAt(),
	})
	if err != nil {
		return LoginResult{}, fmt.Errorf("%s: issue jwt: %w", o.op, err)
	}

	// A full sign-in answers the browser's device token (ruling 2: never a refresh, an impersonation, a
	// step-up, a company switch or a failed attempt).
	var deviceToken DeviceToken
	if s.device != nil {
		deviceToken = o.issueDeviceToken(read.email, read.deviceID)
	}

	return LoginResult{
		AccessToken:          access,
		RefreshTokenPlain:    mintPair.Plaintext,
		AccessTokenExpiresAt: o.now().Add(jwt.AccessTokenTTL),
		PersonID:             s.check.person,
		TenantID:             tn.ID(),
		MembershipID:         s.membership,
		MustChangePassword:   mustChange,
		DeviceToken:          deviceToken,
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
// Lock order here: person (no key update, then share) → logins (share) → the NEW family row. See
// sql/persons.sql. Returns the family and the target login's authority, stamp and must-change flag read
// under that lock.
func (o sessionOpener) insertSession(ctx context.Context, s sessionStart, tenantID tenancy.ID, firstHash refreshtoken.TokenHash) (sessionRead, error) {
	var read sessionRead
	membershipID := s.membership
	err := o.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		cur, l, proven, err := o.recheck(ctx, s.check, membershipID)
		if err != nil {
			return err
		}
		if err := o.checkSessionTarget(ctx, s.check.person, membershipID, tenantID, s.check.refused); err != nil {
			return err
		}
		// After the login's SHARE lock: an authority change either committed before it and is read
		// here with its new stamp, or waits to rotate the stamp until this transaction commits.
		claims, err := o.authorityOf(ctx, membershipID, tenantID)
		if err != nil {
			return err
		}
		now := o.now()
		signedInAt := s.signedInAt
		if signedInAt.IsZero() {
			signedInAt = now
		}
		left := signedInAt.Add(o.refreshTTL).Sub(now)
		if left <= 0 {
			return ErrSessionNotCurrent
		}
		family, err := refreshtoken.NewFamilyWithProof(
			o.newFamilyID(), o.newTokenID(), s.check.person, tenantID, s.deviceLabel, firstHash,
			min(idleLifetime(o.idleTTL, o.refreshTTL), left), proven, now,
		)
		if err != nil {
			return fmt.Errorf("%s: construct family: %w", o.op, err)
		}
		family.ContinueSignIn(signedInAt)
		if !s.mfaAt.IsZero() {
			family.RecordSecondFactor(s.mfaAt)
		}
		if !s.stepUpAt.IsZero() {
			family.KeepStepUp(s.stepUpAt)
		}
		if err := o.families.Add(ctx, family); err != nil {
			return fmt.Errorf("%s: persist family: %w", o.op, err)
		}
		in := person.SessionCompany{TenantID: family.TenantID().String(), MembershipID: membershipID.String()}
		if err := o.replaceSession(ctx, s.check.person, family.ID(), in, s.from); err != nil {
			return err
		}
		read = sessionRead{family: family, stamp: l.SecurityStamp().String(), mustChange: l.MustChangePassword(), email: cur.Email(), claims: claims}
		if s.device != nil {
			id, err := o.trustBrowser(ctx, cur.Email(), s.check.person, *s.device, s.check.refused)
			if err != nil {
				return err
			}
			read.deviceID = id
		}
		return nil
	})
	if err != nil {
		return sessionRead{}, refusalItself(err)
	}
	return read, nil
}

// recheck runs, in the session transaction, the check's first step (the login's clear) and then
// re-reads the person and the target membership's login under a SHARE lock: gone is the check's
// refusal, a credential no longer the proved one its proof's; with the credential still the proved
// one, a person who may no longer sign in answers [ErrAccountSuspended] (web contract A-2) and an
// admin's temporary password whose lifetime ended [ErrTemporaryPasswordExpired] (ADR 0078), the
// answers a right password gets at the front door. A login owned by another person (the membership
// moved to another email) is gone.
func (o sessionOpener) recheck(ctx context.Context, c credentialCheck, target memberid.ID) (*person.Person, *login.Login, []refreshtoken.Proof, error) {
	if c.before != nil {
		if err := c.before(ctx); err != nil {
			return nil, nil, nil, err
		}
	}
	cur, err := o.persons.GetByIDForShare(ctx, c.person)
	if err != nil {
		if errors.Is(err, person.ErrNotFound) {
			return nil, nil, nil, c.refused
		}
		return nil, nil, nil, fmt.Errorf("%s: re-read person: %w", o.op, err)
	}
	l, err := o.recheckLogin(ctx, target, c.refused)
	if err != nil {
		return nil, nil, nil, err
	}
	if l.PersonID() != c.person {
		return nil, nil, nil, c.refused
	}
	proven, err := c.proof(ctx, cur, l)
	if err != nil {
		return nil, nil, nil, err
	}
	if !cur.MaySignIn() {
		return nil, nil, nil, ErrAccountSuspended
	}
	if l.TemporaryPasswordExpired(o.now()) {
		return nil, nil, nil, ErrTemporaryPasswordExpired
	}
	return cur, l, proven, nil
}

// authorityOf hydrates the membership (roles and overrides) and resolves what it permits, in the
// session transaction.
func (o sessionOpener) authorityOf(ctx context.Context, id memberid.ID, tenantID tenancy.ID) (permissions.AuthClaims, error) {
	m, err := o.authRouter.LoadMembership(ctx, id)
	if err != nil {
		return permissions.AuthClaims{}, fmt.Errorf("%s: load membership: %w", o.op, err)
	}
	// The session step is the entry point: no upstream middleware has bound the tenant.
	claims, err := o.resolver.ResolveAuth(tenancy.WithID(ctx, tenantID), m)
	if err != nil {
		return permissions.AuthClaims{}, fmt.Errorf("%s: resolve permissions: %w", o.op, err)
	}
	return claims, nil
}

// loginRead is one of the two reads of a login: plain ([login.Repository] GetByID) or under a SHARE lock.
type loginRead func(ctx context.Context, id memberid.ID) (*login.Login, error)

// recheckLogin re-reads a membership's login under a SHARE lock; one that is gone, or has no
// password, is refused.
func (o sessionOpener) recheckLogin(ctx context.Context, id memberid.ID, refused error) (*login.Login, error) {
	return o.recheckLoginBy(ctx, o.logins.GetByIDForShare, id, refused)
}

func (o sessionOpener) recheckLoginBy(ctx context.Context, read loginRead, id memberid.ID, refused error) (*login.Login, error) {
	l, err := read(ctx, id)
	switch {
	case errors.Is(err, login.ErrNotFound):
		return nil, refused
	case err != nil:
		return nil, fmt.Errorf("%s: re-read login: %w", o.op, err)
	case !l.HasCredential():
		return nil, refused
	}
	return l, nil
}

// lockLogins takes the login rows of every id FOR SHARE, once each, in membership order: the order a
// registration of failed passwords locks them in ([login.AttemptCounter.UpdateByIDsOnFailedLogins]). A session
// transaction takes it right after the person row, before its first write to a login, so every later login
// lock (a clear or a revert on the login's own row, the target's re-read, the trust's re-reads, the second
// step's re-proof in company-name order) is one it already holds, and a stranger's registration, which
// locks the same rows in the same order, can queue behind this transaction but never cross it (review F7 fix
// wave 1, N1: a mixed attempt reverted the higher login's row before it re-read the lower). A login gone
// since is skipped: the step that needs it refuses with its own answer.
func (o sessionOpener) lockLogins(ctx context.Context, ids ...[]memberid.ID) error {
	var all []memberid.ID
	for _, s := range ids {
		all = append(all, s...)
	}
	slices.Sort(all)
	for _, id := range slices.Compact(all) {
		if _, err := o.logins.GetByIDForShare(ctx, id); err != nil && !errors.Is(err, login.ErrNotFound) {
			return fmt.Errorf("%s: lock the login: %w", o.op, err)
		}
	}
	return nil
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

// replaceSession makes the new family the person's session in its company and ends every other
// session of the same login (owner decision 2026-11-29: "1 person can login from 1 device at a
// time only. If he tries to sign in from other device sign out from other one."; per login since
// the ADR 0079 amendment fix round 1, I1: a login is (company, email), so a sign-in to X never
// ends, or is told to, the person's sessions in another company). In the session transaction,
// after the family insert: the person row (NO KEY UPDATE) records the session, which evicts the
// cached session guard after the commit, so every access token of the replaced session answers
// 401 session_replaced on its very next request; then the person's other refresh families in
// that company are revoked (session_replaced; one outbox event and audit row each), and, for a
// switch, the session the device moved from (from, company_switched). Lock order person → family
// rows, as the credential changes take them. Two sign-ins of one person serialise on the person
// row, so the one that commits last is the one session left there: the last sign-in wins.
func (o sessionOpener) replaceSession(ctx context.Context, id person.ID, session refreshtoken.FamilyID, in person.SessionCompany, from refreshtoken.FamilyID) error {
	now := o.now()
	if err := o.persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		if err := p.StartSession(person.SessionID(session), in, now); err != nil {
			return false, err
		}
		p.EndSession(person.SessionID(from), now)
		return true, nil
	}); err != nil {
		return fmt.Errorf("%s: start session: %w", o.op, err)
	}
	sameLogin := func(f *refreshtoken.Family) bool {
		return f.ID() != session && f.ID() != from && f.TenantID().String() == in.TenantID
	}
	if err := revokeFamiliesWhere(ctx, o.families, id, sameLogin, refreshtoken.RevokeReasonSessionReplaced, now); err != nil {
		return fmt.Errorf("%s: end the other sessions: %w", o.op, err)
	}
	if from.IsZero() {
		return nil
	}
	moved := func(f *refreshtoken.Family) bool { return f.ID() == from }
	if err := revokeFamiliesWhere(ctx, o.families, id, moved, refreshtoken.RevokeReasonCompanySwitched, now); err != nil {
		return fmt.Errorf("%s: end the session switched from: %w", o.op, err)
	}
	return nil
}

// checkSessionTarget re-reads the membership and its tenant inside the session transaction (no
// lock): refused when the membership is gone, not Active, another person's or moved; the
// tenant's status by name when its members may not sign in. The credential was proved (and is
// still the stored one), so naming the status reveals nothing to someone who does not know it.
// An unknown (never persisted) status stays the ordinary refusal.
func (o sessionOpener) checkSessionTarget(ctx context.Context, id person.ID, membershipID memberid.ID, tenantID tenancy.ID, refused error) error {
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

// reproved is proofs with membership id's proof at stamp, added when it is missing.
func reproved(proofs []refreshtoken.Proof, id memberid.ID, stamp string) []refreshtoken.Proof {
	for i, p := range proofs {
		if p.MembershipID == id.String() {
			proofs[i].Stamp = stamp
			return proofs
		}
	}
	return append(proofs, refreshtoken.Proof{MembershipID: id.String(), Stamp: stamp})
}

// unixTime is unix seconds as a time, the zero time for zero.
func unixTime(sec int64) time.Time {
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}
