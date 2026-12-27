package command

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RefreshCommand carries the plaintext refresh-token presented by the
// client. The handler hashes it server-side and looks up the family by
// hash — plaintext NEVER reaches a query.
//
// No PersonID, no TenantID — the family carries them. Per security.md
// "Refresh token — family pattern": tokens self-identify by hash lookup.
type RefreshCommand struct {
	RefreshTokenPlain string
}

// RefreshResult mirrors LoginResult — same access+refresh pair shape.
type RefreshResult struct {
	AccessToken          string
	RefreshTokenPlain    string
	AccessTokenExpiresAt time.Time
	PersonID             person.ID
	TenantID             tenancy.ID
	MembershipID         memberid.ID
	// MustChangePassword mirrors the claim minted into AccessToken.
	MustChangePassword bool
}

// ----- Handler errors --------------------------------------------------------

// ErrRefreshRejected is the SINGLE error for every refresh-failure
// path: unknown hash, revoked family, expired token, reuse detected.
// Identical shape defeats family-id enumeration. Reuse-detected
// causes the family to be revoked as a side effect (RFC 9700 §4.13).
var ErrRefreshRejected = errors.New("refresh: rejected")

// ErrSessionExpired accompanies [ErrRefreshRejected] (both match errors.Is) when
// the refused token belongs to a session that reached its absolute lifetime
// (Refresh.AbsoluteTTL from the login): the BFF maps it to "your session ended,
// sign in again" instead of a generic failure. It reveals nothing a holder of the
// token does not know, and it is the only refusal the answer names.
var ErrSessionExpired = errors.New("refresh: session reached its absolute lifetime")

// ErrSessionReplaced accompanies [ErrRefreshRejected] (both match errors.Is) when the
// refused token's session is no longer its login's session: they signed in with it on
// another device, which ended this one (one device per login, owner decision
// 2026-11-29), or switched company (ADR 0079). The BFF maps it to "You were signed out because you signed in on
// another device". It is only given for a token the caller already holds.
var ErrSessionReplaced = errors.New("refresh: the person signed in on another device")

// revokeReasonMembershipNotActive is the revocation reason of a family whose person no longer
// holds an Active membership in the family's company when it is refreshed.
const revokeReasonMembershipNotActive = "membership-not-active"

// idleLifetime is the lifetime of one refresh token: the idle lifetime
// (Refresh.SlidingTTL), never more than the absolute one. An unset (or too long)
// idle lifetime means the absolute lifetime alone bounds the session; the host
// always passes a validated value (config.Validate: positive and shorter than the
// absolute lifetime), the fallback only keeps hand-built configurations working.
func idleLifetime(idle, absolute time.Duration) time.Duration {
	if idle <= 0 || idle > absolute {
		return absolute
	}
	return idle
}

// ----- Handler ---------------------------------------------------------------

// RefreshHandler rotates the refresh-token chain + reissues a JWT.
// Per RFC 9700 §4.13 + security.md "Refresh token rotation".
type RefreshHandler struct {
	families    refreshtoken.Repository
	persons     person.Repository
	logins      login.Repository
	memberships membership.Repository
	tenants     tenant.Repository
	resolver    *permissions.Resolver
	uow         pg.UnitOfWork
	jwt         *jwt.Issuer
	now         func() time.Time
	newTokenID  func() refreshtoken.TokenID
	// refreshTTL is Refresh.AbsoluteTTL: the absolute lifetime of a family counted
	// from its creation (a rotation never extends a session past it, see
	// Family.RotateWithGrace).
	refreshTTL time.Duration
	// idleTTL is Refresh.SlidingTTL: the lifetime of ONE refresh token, extended by
	// every rotation up to the absolute deadline.
	idleTTL time.Duration
	// graceWindow is how long a just-rotated token may be presented again and
	// receive the same successor (zero: strict rotation, ADR 0068 D10).
	graceWindow time.Duration
	// successorKey keys the deterministic successor derivation
	// (refreshmint.DeriveSuccessorKey of the JWT signing secret).
	successorKey []byte
	// bindingKey keys the HMAC that binds a consumed token to its client
	// (refreshmint.DeriveClientBindingKey of successorKey).
	bindingKey []byte

	// log and graceReplays are the telemetry of a grace replay: a structured line
	// and the counter leadkart.identity.refresh_grace_replays{outcome}. log is nil
	// until [RefreshHandler.WithLogger] (tests); the counter is a no-op without a
	// meter provider.
	log          *slog.Logger
	graceReplays metric.Int64Counter

	// attempts is the per-session budget of refreshes, required by the constructor: the
	// handler refreshes a session at most as often as it allows, keyed by the person whose
	// family the presented token belongs to (one device per login, so at most one session per
	// company the person is in;
	// review PSR-M1; owner decision 2026-11-29: the credential routes meet no per-address
	// limit). A refused refresh rotates nothing and answers [signin.TooManyAttemptsError]; a token
	// that names no session spends nothing.
	attempts AttemptLimiter
}

// WithLogger returns the handler logging every grace replay (a WARN for a refused
// one). The line carries the family id and the outcome, never a token, a client
// address or a binding.
func (h RefreshHandler) WithLogger(log *slog.Logger) RefreshHandler {
	h.log = log
	return h
}

// Grace-replay outcomes: the values of the `outcome` attribute of
// leadkart.identity.refresh_grace_replays and of the log line.
const (
	graceOutcomeSameClient         = "same_client"
	graceOutcomeRefusedOtherClient = "refused_other_client"
	graceOutcomeRefusedLimit       = "refused_limit"
)

// NewRefreshHandler wires the handler.
func NewRefreshHandler(
	families refreshtoken.Repository,
	persons person.Repository,
	logins login.Repository,
	memberships membership.Repository,
	tenants tenant.Repository,
	resolver *permissions.Resolver,
	jwtIssuer *jwt.Issuer,
	attempts AttemptLimiter,
	now func() time.Time,
	refreshTTL time.Duration,
	idleTTL time.Duration,
	graceWindow time.Duration,
	successorKey []byte,
	newTokenID func() refreshtoken.TokenID,
	uow pg.UnitOfWork,
) RefreshHandler {
	if len(successorKey) < refreshmint.SuccessorKeyLen {
		panic("command: NewRefreshHandler requires a successor key of at least 32 bytes")
	}
	if attempts == nil {
		panic("command: NewRefreshHandler requires the attempt budget")
	}
	if logins == nil {
		panic("command: NewRefreshHandler requires the logins")
	}
	if now == nil || newTokenID == nil || uow == nil {
		panic("command: NewRefreshHandler now, newTokenID and uow required")
	}
	bindingKey, err := refreshmint.DeriveClientBindingKey(successorKey)
	if err != nil {
		panic(fmt.Errorf("command: NewRefreshHandler client binding key: %w", err))
	}
	counter, cerr := otel.Meter("leadkart/identity").Int64Counter("leadkart.identity.refresh_grace_replays",
		metric.WithDescription("Presentations of a just-rotated refresh token inside its grace window, by outcome."))
	if cerr != nil {
		counter = nil
	}
	return RefreshHandler{
		bindingKey:   bindingKey,
		graceReplays: counter,
		families:     families,
		persons:      persons,
		logins:       logins,
		memberships:  memberships,
		tenants:      tenants,
		uow:          uow,
		resolver:     resolver,
		jwt:          jwtIssuer,
		attempts:     attempts,
		now:          now,
		newTokenID:   newTokenID,
		refreshTTL:   refreshTTL,
		idleTTL:      idleTTL,
		graceWindow:  graceWindow,
		successorKey: successorKey,
	}
}

// Handle executes the rotation flow:
//
//  1. Hash the presented plaintext.
//  2. Look up family by hash → ErrRefreshRejected if not found.
//  3. Derive the successor ⟨plaintext, hash⟩ from the presented token and the
//     family id (deterministic: a re-presentation inside the grace window
//     derives the SAME successor).
//  4. UpdateByID closure (family row locked FOR NO KEY UPDATE) runs
//     Family.RotateWithGrace(presentedHash, successorHash, grace).
//     - A grace replay writes nothing and carries on with the same successor.
//     - On reuse-detection: aggregate emits RevokedEvent; the closure
//     returns shouldPersist=true alongside ErrReuseDetected so the
//     revocation is committed. Caller receives ErrRefreshRejected.
//     - On any other rotate error: returns ErrRefreshRejected.
//  5. Resolve Person + Tenant + Membership for the new JWT claims.
//  6. Issue JWT.
func (h RefreshHandler) Handle(ctx context.Context, cmd RefreshCommand) (RefreshResult, error) {
	// 1-2. Hash the presented token, look up its family and spend the session's budget.
	presentedHash, family, err := h.presentedFamily(ctx, cmd.RefreshTokenPlain)
	if err != nil {
		return RefreshResult{}, err
	}

	// 3. Derive the successor. Deterministic (HMAC of family id and presented
	//    plaintext under a key derived from the JWT secret): only the hash is
	//    ever stored, and a replay inside the grace window yields the same one.
	mintPair, err := refreshmint.Successor(h.successorKey, family.ID(), cmd.RefreshTokenPlain)
	if err != nil {
		return RefreshResult{}, fmt.Errorf("refresh: derive successor: %w", err)
	}

	// 4. Rotate inside UpdateByID closure.
	//
	//    Reuse-detection is the security-critical branch: when the
	//    presented hash matches a CONSUMED token, the aggregate revokes
	//    the entire family + emits RevokedEvent; the closure MUST
	//    return shouldPersist=true to commit that state, but the outer
	//    Handle returns ErrRefreshRejected.
	now := h.now()
	// The client is the request context's name for the caller (the same key the
	// rate limiters use); only an HMAC of it is stored.
	client := refreshmint.ClientBinding(h.bindingKey, family.ID(), argon2.ClientFrom(ctx))
	var rotateErr error
	var graceOutcome refreshtoken.RotationOutcome
	uerr := h.families.UpdateByID(ctx, family.ID(), func(f *refreshtoken.Family) (bool, error) {
		outcome, err := f.RotateWithGrace(refreshtoken.RotationParams{NextTokenID: h.newTokenID(),
			Presented:   presentedHash,
			Candidate:   mintPair.Hash,
			TTL:         idleLifetime(h.idleTTL, h.refreshTTL),
			AbsoluteTTL: h.refreshTTL,
			GraceWindow: h.graceWindow,
			Client:      client,
			Now:         now,
		})
		graceOutcome = outcome
		if err == nil {
			// A grace replay moves one counter on the consumed token (persisted, under
			// the family row lock) and returns the same successor. Every later step
			// (person, membership, the family re-read) still runs, so a replay never
			// outlives a revocation.
			return true, nil
		}
		// Reuse-detection mutates the aggregate (revokes); persist that
		// mutation but propagate nothing — the outer Handle decides
		// whether to translate to ErrRefreshRejected.
		if errors.Is(err, refreshtoken.ErrReuseDetected) || errors.Is(err, refreshtoken.ErrSessionExpired) {
			rotateErr = err
			return true, nil
		}
		// Other rotate errors (revoked, expired, unknown-token): no
		// state change to persist; surface the error directly.
		rotateErr = err
		return false, nil
	})
	if uerr != nil {
		return RefreshResult{}, fmt.Errorf("refresh: persist rotation: %w", uerr)
	}
	h.recordGrace(ctx, family.ID(), graceOutcome)
	if rotateErr != nil {
		switch {
		case errors.Is(rotateErr, refreshtoken.ErrSessionExpired):
			return RefreshResult{}, fmt.Errorf("%w (%w)", ErrRefreshRejected, ErrSessionExpired)
		case errors.Is(rotateErr, refreshtoken.ErrSessionReplaced):
			return RefreshResult{}, refreshReplaced()
		}
		return RefreshResult{}, ErrRefreshRejected
	}

	// 5. Resolve Person + Tenant + Membership for new JWT.
	p, err := h.personForSession(ctx, family, now)
	if err != nil {
		return RefreshResult{}, err
	}

	tn, err := h.usableTenant(ctx, family, now)
	if err != nil {
		return RefreshResult{}, err
	}

	// 6. The membership's permissions and its login's stamp, read as one state. A claim change
	//    since the previous JWT propagates within AccessTokenTTL of the next refresh.
	m, l, authClaims, err := h.sessionAuthority(ctx, tn.ID(), p.ID())
	switch {
	// No Active membership in the family's company any more (switched off, left), or no login:
	// reject and revoke; the person signs in again and chooses among the companies they still have
	// (ADR 0079).
	case errors.Is(err, membership.ErrNotFound), errors.Is(err, login.ErrNotFound):
		return RefreshResult{}, h.revokeRefused(ctx, family, revokeReasonMembershipNotActive, now, ErrRefreshRejected)
	case err != nil:
		return RefreshResult{}, err
	}
	// A must-change session cannot outlive the temporary password it signed in with (re-review 2
	// RR2-M7); the person signs in again with a new one.
	if l.TemporaryPasswordExpired(now) {
		return RefreshResult{}, h.revokeRefused(ctx, family, revokeReasonTemporaryPasswordExpired, now,
			fmt.Errorf("%w (%w)", ErrRefreshRejected, ErrTemporaryPasswordExpired))
	}

	// 7. Re-read the family AFTER the person was read. A password change revokes
	//    every family in the transaction that rotates the stamp; if the person
	//    read above already saw the new stamp, the revocation is visible here too,
	//    and a family that was rotated a moment before the change must not turn
	//    into an unflagged token for the new stamp. If the person read saw the old
	//    stamp, the token carries it and is stale on arrival.
	current, err := h.families.GetByID(ctx, family.ID())
	if err != nil {
		return RefreshResult{}, fmt.Errorf("refresh: re-read family: %w", err)
	}
	if current.IsRevoked() {
		if current.WasReplaced() {
			return RefreshResult{}, refreshReplaced()
		}
		return RefreshResult{}, ErrRefreshRejected
	}

	// 8. Issue new JWT.
	access, err := h.jwt.Issue(jwt.IssueArgs{
		PersonID:      p.ID().String(),
		TenantID:      tn.ID().String(),
		TenantSlug:    tn.Slug().String(),
		MembershipID:  m.ID().String(),
		SecurityStamp: l.SecurityStamp().String(),
		IsPlatform:    tn.Slug().String() == tenancy.PlatformSlug, // match login.go — platform scope must survive refresh
		IsSuperUser:   authClaims.IsSuperUser,
		Permissions:   permission.ClaimNames(authClaims.Permissions, tn.Slug().String()),
		Rank:          rankClaim(authClaims.Rank),
		// Minted from the stored login, like sign-in: the flag survives refresh and
		// is gone with the first token after the password change.
		MustChangePassword: l.MustChangePassword(),
		FamilyID:           family.ID().String(),
		// The session's sign-in factors and its last step-up ride every refresh (production lane).
		Amr:      jwt.AmrOf(family.MfaAt()),
		StepUpAt: family.StepUpAt(),
	})
	if err != nil {
		return RefreshResult{}, fmt.Errorf("refresh: issue jwt: %w", err)
	}

	return RefreshResult{
		AccessToken:          access,
		RefreshTokenPlain:    mintPair.Plaintext,
		AccessTokenExpiresAt: now.Add(jwt.AccessTokenTTL),
		PersonID:             p.ID(),
		TenantID:             tn.ID(),
		MembershipID:         m.ID(),
		MustChangePassword:   l.MustChangePassword(),
	}, nil
}

// sessionAuthority reads the person's Active membership in tenantID, its login and what it permits
// in one transaction. The login is SHARE-locked first: an authority change rotates the stamp in its
// own transaction, so it is either read here whole or waits until this read commits. The
// permissions can never be older than the stamp the token carries.
func (h RefreshHandler) sessionAuthority(ctx context.Context, tenantID tenancy.ID, personID person.ID) (m *membership.Membership, l *login.Login, claims permissions.AuthClaims, err error) {
	// The resolver's role query is tenant-bound; refresh is the entry point, no upstream
	// middleware has bound it.
	ctx = tenancy.WithID(ctx, tenantID)
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		found, err := h.memberships.GetActiveForPersonInTenant(ctx, tenantID, personID)
		if err != nil {
			return fmt.Errorf("refresh: resolve membership: %w", err)
		}
		if l, err = h.logins.GetByIDForShare(ctx, found.ID()); err != nil {
			return fmt.Errorf("refresh: resolve login: %w", err)
		}
		// Read again under the lock: the first read only named the login.
		if m, err = h.memberships.GetActiveForPersonInTenant(ctx, tenantID, personID); err != nil {
			return fmt.Errorf("refresh: resolve membership: %w", err)
		}
		if claims, err = h.resolver.ResolveAuth(ctx, m); err != nil {
			return fmt.Errorf("refresh: resolve permissions: %w", err)
		}
		return nil
	})
	return m, l, claims, err
}

// revokeRefused revokes the refused session's family, best effort, and answers refusal.
func (h RefreshHandler) revokeRefused(ctx context.Context, family *refreshtoken.Family, reason string, now time.Time, refusal error) error {
	_ = h.families.UpdateByID(ctx, family.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke(reason, now)
	})
	return refusal
}

// revokeReasonTemporaryPasswordExpired is the revocation reason of a must-change session
// refused at refresh because its temporary password's lifetime ended (re-review 2 RR2-M7).
const revokeReasonTemporaryPasswordExpired = "temporary_password_expired"

// refreshReplaced is the refusal of a session another one ended: a sign-in on another device or
// a company switch.
func refreshReplaced() error {
	return fmt.Errorf("%w (%w)", ErrRefreshRejected, ErrSessionReplaced)
}

// personForSession reads the family's person after the rotation and refuses (revoking
// the family) a person who may not sign in any more, or a family that is not the
// person's current session in its company (one device per login): a sign-in to that
// company on another device, or a switch away, committed meanwhile (its own revocation
// of this family may not be visible yet), or the session predates the record. A session that is not current never gets a token,
// whose every request would be refused anyway.
func (h RefreshHandler) personForSession(ctx context.Context, family *refreshtoken.Family, now time.Time) (*person.Person, error) {
	p, err := h.persons.GetByID(ctx, family.PersonID())
	if err != nil {
		return nil, fmt.Errorf("refresh: resolve person: %w", err)
	}
	if !p.MaySignIn() {
		// Person was deactivated or globally suspended AFTER family
		// creation (a suspension's cascade may lag the next refresh): kill the
		// family + reject, so the silent refresh never mints a token for them.
		_ = h.families.UpdateByID(ctx, family.ID(), func(f *refreshtoken.Family) (bool, error) {
			return true, f.Revoke("person-no-longer-active", now)
		})
		return nil, ErrRefreshRejected
	}
	if p.SessionIn(family.TenantID()) != person.SessionID(family.ID()) {
		_ = h.families.UpdateByID(ctx, family.ID(), func(f *refreshtoken.Family) (bool, error) {
			return true, f.Revoke(refreshtoken.RevokeReasonSessionReplaced, now)
		})
		return nil, refreshReplaced()
	}
	return p, nil
}

// presentedFamily hashes the presented plaintext, looks its family up by that hash and
// spends one attempt of that session's (its person's) budget. A token that names no family is
// [ErrRefreshRejected] and spends nothing.
func (h RefreshHandler) presentedFamily(ctx context.Context, plain string) (refreshtoken.TokenHash, *refreshtoken.Family, error) {
	if len(plain) > refreshmint.MaxPresentedLen {
		return refreshtoken.TokenHash{}, nil, ErrRefreshRejected // longer than any minted token: unknown, unhashed
	}
	presentedHash, err := refreshtoken.NewTokenHash(refreshmint.HashOf(plain))
	if err != nil {
		return refreshtoken.TokenHash{}, nil, ErrRefreshRejected
	}
	family, err := h.families.GetByTokenHash(ctx, presentedHash)
	if err != nil {
		if errors.Is(err, refreshtoken.ErrNotFound) {
			return refreshtoken.TokenHash{}, nil, ErrRefreshRejected
		}
		return refreshtoken.TokenHash{}, nil, fmt.Errorf("refresh: lookup family: %w", err)
	}
	// Keyed by the person (one device per login: a session per company at most), not the
	// family id, so the limiter's keys are bounded by the number of people: refresh
	// tokens kept from revoked families cannot fill its key table (review PSR-M1).
	if err := spendAttempt(h.attempts, family.PersonID().String()); err != nil {
		return refreshtoken.TokenHash{}, nil, err
	}
	return presentedHash, family, nil
}

// usableTenant loads the family's tenant and ends the session of a member of a
// company that is not active (owner ruling 2026-11-21): the family is revoked, so the
// silent refresh never mints a token for it, and the next sign-in answers the login's
// own tenant_suspended / tenant_not_active. A reactivated tenant does not
// bring the family back; its members sign in again. A suspended tenant answers
// [ErrRefreshRejected] together with [ErrTenantSuspended] (the BFF shows "your company
// is suspended"); a pending one together with
// [ErrTenantNotActive]; any other unusable status is a plain [ErrRefreshRejected].
func (h RefreshHandler) usableTenant(ctx context.Context, family *refreshtoken.Family, now time.Time) (*tenant.Tenant, error) {
	tn, err := h.tenants.GetByID(ctx, family.TenantID())
	if err != nil {
		return nil, fmt.Errorf("refresh: resolve tenant: %w", err)
	}
	if tn.MembersMaySignIn() {
		return tn, nil
	}
	reason, rejected := "tenant_unavailable", ErrRefreshRejected
	switch tn.Status() {
	case tenant.StatusSuspended:
		reason = "tenant_suspended"
		rejected = fmt.Errorf("%w (%w)", ErrRefreshRejected, ErrTenantSuspended)
	case tenant.StatusPending:
		reason = "tenant_not_active"
		rejected = fmt.Errorf("%w (%w)", ErrRefreshRejected, ErrTenantNotActive)
	}
	_ = h.families.UpdateByID(ctx, family.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke(reason, now)
	})
	return nil, rejected
}

// recordGrace counts and logs a presentation of a just-rotated token (the three
// outcomes of RotationOutcome that are grace cases; a first rotation and every other
// kind of reuse are not). The refused kinds also left a family revocation with reason
// reuse_detected in the outbox (the SIEM subscriber's trigger): that is their audit
// event, so none is added here.
func (h RefreshHandler) recordGrace(ctx context.Context, id refreshtoken.FamilyID, outcome refreshtoken.RotationOutcome) {
	var label string
	switch outcome {
	case refreshtoken.RotationGraceReplay:
		label = graceOutcomeSameClient
	case refreshtoken.RotationRefusedOtherClient:
		label = graceOutcomeRefusedOtherClient
	case refreshtoken.RotationRefusedLimit:
		label = graceOutcomeRefusedLimit
	default:
		return
	}
	if h.graceReplays != nil {
		h.graceReplays.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", label)))
	}
	if h.log == nil {
		return
	}
	if outcome == refreshtoken.RotationGraceReplay {
		h.log.InfoContext(ctx, "refresh token replayed inside its grace window", "outcome", label, "family_id", id.String())
		return
	}
	h.log.WarnContext(ctx, "refresh token replay refused: the family is revoked", "outcome", label, "family_id", id.String())
}
