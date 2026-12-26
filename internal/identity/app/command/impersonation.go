package command

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// ImpersonationEventEnqueuer writes the session events (identity.impersonation_started.v1,
// identity.impersonation_ended.v1) to the outbox, in the unit of work already open in ctx. No
// aggregate carries them: the session store is not transactional.
type ImpersonationEventEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// ----- CreateImpersonationSession -------------------------------------------

// CreateImpersonationSessionCommand opens a new operator session
// targeting a specific tenant. Reason MUST be ≥ 10 chars per the
// session VO + DPDP §12 / SOC2 CC4.1 audit requirement.
//
// OperatorID arrives from the verified JWT Subject; never from body.
// OperatorSecurityStamp arrives from the verified JWT security_stamp
// claim — the scoped impersonation token reuses it so the operator
// rotating their stamp (password change, etc.) kills the impersonation
// session naturally (existing RequireFreshStamp middleware enforces).
//
// OperatorSessionID arrives from the verified JWT family_id claim: the operator's own
// device session. An impersonation session is not a device; it lives inside the
// session it was opened from, so the scoped token carries that family_id and dies with
// it (the operator signing in on another device ends both, 401 session_replaced).
type CreateImpersonationSessionCommand struct {
	OperatorID            string
	OperatorSecurityStamp string
	OperatorSessionID     string
	TargetTenantID        tenancy.ID
	Reason                string
	Duration              time.Duration // 0 = default 30min; capped at 4h
	// OperatorIsSuperUser is the operator's own is_super_user claim: the session token is
	// downgraded, so the flag rides in its act claim and in the session events (ADR 0087).
	OperatorIsSuperUser bool
	// OperatorStepUpAt is the operator token's last step-up (zero: none): starting a session needs
	// one in the last [mfa.StepUpFreshFor] when the gate asks the operator ([StepUpGate]).
	OperatorStepUpAt time.Time
}

// CreateImpersonationSessionResult is the wire-friendly outcome.
//
// Per ADR 0045 — the scoped access token is bound to the session
// lifetime (no separate refresh token for impersonation; AWS STS
// AssumeRole canon — re-open the session if you need longer than 4h).
// Operator's NORMAL refresh-token family is unaffected; they continue
// using it for their platform-tier requests outside the session.
type CreateImpersonationSessionResult struct {
	SessionID               string
	TenantDisplayName       string // the target tenant's current display name
	ExpiresAtUTC            time.Time
	AccessToken             string    // NEW (Wave 4) — scoped JWT
	AccessTokenExpiresAtUTC time.Time // NEW (Wave 4) — same as session expiry
}

// ErrImpersonationInvalid surfaces from session-creation rejection
// (missing inputs, reason too short, duration too long).
var ErrImpersonationInvalid = errors.New("impersonation: invalid input")

// ErrImpersonationTargetMissing surfaces when the target tenant
// can't be resolved (slug fetch fails). Distinct from
// ErrImpersonationInvalid so the HTTP layer can return 404 vs 422.
var ErrImpersonationTargetMissing = errors.New("impersonation: target tenant not found")

// ErrImpersonationTargetNotActive surfaces when the target company is not active
// (pending or suspended). A session writes into the company with tenant-admin
// authority, so it is refused like an operator's X-Tenant-Id write to such a company
// (409 tenant_not_active); the operator reads and reactivates it through the scope
// routes instead (review G2b M3).
var ErrImpersonationTargetNotActive = errors.New("impersonation: target tenant is not active")

// CreateImpersonationSessionHandler runs the create flow.
//
// Dependencies per ADR 0045:
//   - store: session record persistence (Postgres, identity.impersonation_sessions; see ADR 0069 "Impersonation sessions are alive")
//   - tenants: resolve target tenant for slug-anchored authz checks
//   - issuer: mint the scoped JWT pair
//   - now: clock injection for tests
type CreateImpersonationSessionHandler struct {
	store   impersonation.Store
	uow     pg.UnitOfWork
	events  ImpersonationEventEnqueuer
	tenants tenant.Repository
	issuer  *jwt.Issuer
	now     func() time.Time
	// newSessionID mints the session id.
	newSessionID func() string
	// stepUp asks the operator for a recent step-up before a session starts (zero: asks nobody, the
	// unit tests of the session itself).
	stepUp StepUpGate
}

// NewCreateImpersonationSessionHandler wires the handler. uow and events write the session's start
// event in the same step as the session (ADR 0087): no event, no session.
func NewCreateImpersonationSessionHandler(
	store impersonation.Store, uow pg.UnitOfWork, events ImpersonationEventEnqueuer, tenants tenant.Repository, issuer *jwt.Issuer, now func() time.Time, newSessionID func() string,
) CreateImpersonationSessionHandler {
	if store == nil {
		panic("command: NewCreateImpersonationSessionHandler store required")
	}
	if uow == nil || events == nil {
		panic("command: NewCreateImpersonationSessionHandler uow and events required")
	}
	if tenants == nil {
		panic("command: NewCreateImpersonationSessionHandler tenants required")
	}
	if issuer == nil {
		panic("command: NewCreateImpersonationSessionHandler issuer required")
	}
	if now == nil || newSessionID == nil {
		panic("command: NewCreateImpersonationSessionHandler now and newSessionID required")
	}
	return CreateImpersonationSessionHandler{store: store, uow: uow, events: events, tenants: tenants, issuer: issuer, now: now, newSessionID: newSessionID}
}

// WithStepUp returns the handler asking operators for a step-up through g (staff two-step sign-in,
// spec call 9: a session starts only within [mfa.StepUpFreshFor] of a step-up when g asks).
func (h CreateImpersonationSessionHandler) WithStepUp(g StepUpGate) CreateImpersonationSessionHandler {
	if g.Factors == nil {
		panic("command: WithStepUp factors required")
	}
	h.stepUp = g
	return h
}

// Handle constructs + persists the session AND mints the scoped JWT.
//
// Steps per ADR 0045 §"Token lifecycle":
//
//  1. Validate inputs (operator ID + target tenant ID present;
//     reason length + duration cap enforced by impersonation.NewSession).
//  2. Persist session record (impersonation.Store.Add, in Postgres, in the unit of work with the start event).
//  3. Resolve target tenant for slug — needed so the scoped JWT
//     carries the correct tenant_slug for slug-anchored authz checks.
//  4. Derive synthetic membership_id from session_id (deterministic;
//     handlers tolerate the missing-membership lookup gracefully).
//  5. Mint scoped JWT via Issuer with:
//     - audience = ImpersonationAudienceClaim
//     - TTL = session lifetime
//     - is_platform = false, is_super_user = false (downgraded)
//     - permissions = [Meta.TenantAdmin] (target-tenant admin authority)
//     - security_stamp = operator's stamp (rotation kills session)
//     - act = {sub=operator, session_id, reason}
func (h CreateImpersonationSessionHandler) Handle(ctx context.Context, cmd CreateImpersonationSessionCommand) (CreateImpersonationSessionResult, error) {
	if cmd.OperatorID == "" {
		return CreateImpersonationSessionResult{}, errors.New("create_impersonation_session: operator id required")
	}
	if cmd.OperatorSecurityStamp == "" {
		return CreateImpersonationSessionResult{}, errors.New("create_impersonation_session: operator security_stamp required")
	}
	if cmd.OperatorSessionID == "" {
		return CreateImpersonationSessionResult{}, errors.New("create_impersonation_session: operator session (family_id) required")
	}
	if cmd.TargetTenantID.IsZero() {
		return CreateImpersonationSessionResult{}, errors.New("create_impersonation_session: target tenant id required")
	}

	// Resolve target tenant first — if it doesn't exist, fail before
	// creating the session record.
	target, err := h.tenants.GetByID(ctx, cmd.TargetTenantID)
	if err != nil {
		if errors.Is(err, tenant.ErrNotFound) {
			return CreateImpersonationSessionResult{}, fmt.Errorf("%w: %s", ErrImpersonationTargetMissing, cmd.TargetTenantID)
		}
		return CreateImpersonationSessionResult{}, fmt.Errorf("create_impersonation_session: resolve target: %w", err)
	}

	// LeadKart staff act in LeadKart's own tenant directly, never through a session: a session there
	// would hold tenant.admin over the platform tenant without any platform permission (G2o B1).
	if target.Slug().String() == tenancy.PlatformSlug {
		return CreateImpersonationSessionResult{}, fmt.Errorf("%w: a session cannot be opened into the platform tenant", ErrImpersonationInvalid)
	}

	if target.Status() != tenant.StatusActive {
		return CreateImpersonationSessionResult{}, fmt.Errorf("%w: %s is %s", ErrImpersonationTargetNotActive, cmd.TargetTenantID, target.Status())
	}

	now := h.now()
	sess, err := impersonation.NewSession(impersonation.ID(h.newSessionID()), cmd.OperatorID, cmd.TargetTenantID.String(), cmd.Reason, cmd.Duration, now)
	if err != nil {
		return CreateImpersonationSessionResult{}, fmt.Errorf("%w: %w", ErrImpersonationInvalid, err)
	}
	// kept with the session: an end the process notices itself (expiry, stamp, sign-in elsewhere) has no
	// request carrying the flag, and its end event still names the Super Admin (review AUD N-2)
	sess = sess.WithOperatorSuperUser(cmd.OperatorIsSuperUser)
	// The step-up is asked last, once the request itself is sound: a target that is gone, the
	// platform tenant, an inactive company or a bad reason never asks for a code.
	if err := h.stepUp.refuses(ctx, cmd.OperatorID, cmd.OperatorStepUpAt, now); err != nil {
		return CreateImpersonationSessionResult{}, err
	}
	// Synthetic membership_id — deterministic from session_id. The
	// handlers that look up Membership rows by this ID will get
	// ErrNotFound (synthetic, not in DB); they fall back to JWT
	// claims for non-membership-bound operations per ADR 0045.
	syntheticMembershipID := syntheticMembershipFromSession(string(sess.ID()))

	// Token TTL = session lifetime (AWS STS AssumeRole pattern).
	tokenTTL := sess.ExpiresAt().Sub(now)

	accessToken, err := h.issuer.Issue(jwt.IssueArgs{
		PersonID:      cmd.OperatorID, // operator's identity (subject)
		TenantID:      target.ID().String(),
		TenantSlug:    target.Slug().String(),
		MembershipID:  syntheticMembershipID,
		SecurityStamp: cmd.OperatorSecurityStamp, // operator's stamp — rotation kills session
		// The operator's device session: a sign-in elsewhere (one device per login)
		// kills the impersonation token with it.
		FamilyID:    cmd.OperatorSessionID,
		IsPlatform:  false, // DOWNGRADED — no platform bypass during session
		IsSuperUser: false, // DOWNGRADED
		// Per ADR 0045: operator gets the tenant-admin meta permission.
		// This is the same permission CompanyOwner has by default; lets
		// operator do anything a normal tenant admin could do, scoped
		// to the target tenant via standard RLS plumbing.
		Permissions: []string{permission.IdentityPermissions.Meta.TenantAdmin},
		Audience:    jwt.ImpersonationAudienceClaim,
		TTL:         tokenTTL,
		Act: &jwt.ActClaim{
			Sub:       cmd.OperatorID,
			SessionID: string(sess.ID()),
			Reason:    cmd.Reason,
			// the operator's own flag: the token is downgraded, the audit still flags the Super Admin
			SuperUser: cmd.OperatorIsSuperUser,
		},
	})
	if err != nil {
		// minted before anything is stored: a failed mint leaves no session and no event
		return CreateImpersonationSessionResult{}, fmt.Errorf("create_impersonation_session: mint token: %w", err)
	}
	if err := h.persist(ctx, sess, cmd.OperatorIsSuperUser); err != nil {
		return CreateImpersonationSessionResult{}, err
	}

	return CreateImpersonationSessionResult{
		SessionID:               string(sess.ID()),
		TenantDisplayName:       target.DisplayName(),
		ExpiresAtUTC:            sess.ExpiresAt(),
		AccessToken:             accessToken,
		AccessTokenExpiresAtUTC: sess.ExpiresAt(),
	}, nil
}

// syntheticMembershipFromSession derives a deterministic 36-char UUID-
// shaped identifier from the session ID. The result is NOT a real
// tenant_memberships row — it's a placeholder claim value so the JWT
// shape stays uniform with regular tenant-admin tokens.
//
// Handlers that look up Membership by this ID get ErrNotFound; they
// MUST fall back to JWT claims for non-membership-bound operations.
// The deterministic shape lets audit traces correlate "every action
// from this session has the same synthetic membership_id".
//
// Format: SHA-256 truncated + UUID-formatted. Not a real UUIDv7
// (since we want determinism, not time-ordering).
func syntheticMembershipFromSession(sessionID string) string {
	h := sha256.Sum256([]byte("leadkart-impersonation-membership-v1:" + sessionID))
	// Format as a v4-shaped UUID string; bits 6-7 of byte 8 set per RFC 4122.
	hex := hex.EncodeToString(h[:16])
	return hex[0:8] + "-" + hex[8:12] + "-4" + hex[13:16] + "-8" + hex[17:20] + "-" + hex[20:32]
}

// ----- EndImpersonationSession ---------------------------------------------

// EndImpersonationSessionCommand revokes the operator's session.
// Idempotent — already-deleted sessions return nil.
//
// Ending the session kills its token at once (ADR 0069 D2): every authenticated
// route asks the session store whether the session named by the token's act
// claim is still there (SecurityStampValidator.IsSessionLive), so the next
// request with the token answers 401 stale_token. The session also disappears
// from the operator's "active sessions" list. The token needs no denylist: the
// store IS the liveness record. Open constraint: the store is per process (see
// ADR 0069), so with more than one API instance the end is seen only by the
// instance that handled it until the token's natural exp (capped at
// session.ExpiresAt).
type EndImpersonationSessionCommand struct {
	OperatorID string
	SessionID  string
	// OperatorIsSuperUser is the caller's is_super_user claim, carried by the end event.
	OperatorIsSuperUser bool
}

// EndImpersonationSessionResult names the session the command ended, for the write's audit row:
// Ended is false when there was nothing of the caller's to end (idempotent).
type EndImpersonationSessionResult struct {
	Ended          bool
	TargetTenantID string
}

// EndImpersonationSessionHandler runs the revoke flow.
type EndImpersonationSessionHandler struct {
	store  impersonation.Store
	uow    pg.UnitOfWork
	events ImpersonationEventEnqueuer
	now    func() time.Time
}

// NewEndImpersonationSessionHandler wires the handler. uow and events write the end event in the same
// step as the removal (ADR 0087): no event, the session stays open.
func NewEndImpersonationSessionHandler(store impersonation.Store, uow pg.UnitOfWork, events ImpersonationEventEnqueuer, now func() time.Time) EndImpersonationSessionHandler {
	if store == nil {
		panic("command: NewEndImpersonationSessionHandler store required")
	}
	if uow == nil || events == nil || now == nil {
		panic("command: NewEndImpersonationSessionHandler uow, events and now required")
	}
	return EndImpersonationSessionHandler{store: store, uow: uow, events: events, now: now}
}

// Handle deletes the session if (a) it exists AND (b) it belongs to
// the caller. Cross-operator deletion is a 404 (not 403) per
// security.md enumeration-safety.
//
// The removal (an atomic take) is inside the unit of work, the end event right after it (ADR 0087): of two
// concurrent ends of one session (this one and an implicit end) only one takes it and only one event is
// written. The store joins the unit of work (Postgres), so a failed event rolls the end back with it: the
// session stays open and leaves no trail. Nothing puts a session back by hand: an ended session never
// reopens (review sec1 I3), and an error from COMMIT may hide a committed event: a trail that says
// "ended" must not meet a live session (review AUD N-2).
func (h EndImpersonationSessionHandler) Handle(ctx context.Context, cmd EndImpersonationSessionCommand) (EndImpersonationSessionResult, error) {
	if cmd.OperatorID == "" {
		return EndImpersonationSessionResult{}, errors.New("end_impersonation_session: operator id required")
	}
	if cmd.SessionID == "" {
		return EndImpersonationSessionResult{}, errors.New("end_impersonation_session: session id required")
	}
	sess, err := h.store.GetByID(ctx, impersonation.ID(cmd.SessionID))
	if errors.Is(err, impersonation.ErrSessionNotFound) {
		return EndImpersonationSessionResult{}, nil // idempotent
	}
	if err != nil {
		return EndImpersonationSessionResult{}, fmt.Errorf("end_impersonation_session: lookup: %w", err)
	}
	if sess.OperatorID() != cmd.OperatorID {
		return EndImpersonationSessionResult{}, nil // collapse cross-operator delete into idempotent no-op
	}
	event, err := sessionEvent(sess, cmd.OperatorIsSuperUser || sess.OperatorIsSuperUser())
	if err != nil {
		return EndImpersonationSessionResult{}, fmt.Errorf("end_impersonation_session: %w", err)
	}
	event.EndReason = string(impersonation.EndedByOperator)
	event.OccurredAtUTC = h.now().UTC()
	var taken bool
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if _, err := h.store.Remove(ctx, impersonation.ID(cmd.SessionID), impersonation.EndedByOperator); errors.Is(err, impersonation.ErrSessionNotFound) {
			return nil // another end took it first (the janitor, expired; the gate; another END): that end writes its own event
		} else if err != nil {
			return fmt.Errorf("delete: %w", err)
		}
		taken = true
		return h.events.EnqueueInTx(ctx, event)
	})
	if err != nil {
		return EndImpersonationSessionResult{}, fmt.Errorf("end_impersonation_session: end event: %w", err)
	}
	if !taken {
		return EndImpersonationSessionResult{}, nil
	}
	return EndImpersonationSessionResult{Ended: true, TargetTenantID: sess.TargetTenantID()}, nil
}

// ----- ImpersonationEnder ---------------------------------------------------

// ImpersonationEnder ends a session the process ends itself: it expired, the operator's stamp rotated,
// or the operator signed in elsewhere (review AUD N-2). It takes the session out of the store and
// writes identity.impersonation_ended.v1 with the reason in one unit of work (review sec1 I3): the
// Postgres store joins the transaction, so either both happen or neither, and an end that fails leaves
// the session to the next try (the request gate refuses its token meanwhile; the janitor retries an
// expired one every tick). The janitor and the request gate call it; no queue sits between.
type ImpersonationEnder struct {
	uow    pg.UnitOfWork
	store  impersonation.Store
	events ImpersonationEventEnqueuer
	now    func() time.Time
}

// implicitEndTimeout bounds one end: detached from its caller's cancellation, so an end under way
// finishes at shutdown or when the request that noticed it goes away.
const implicitEndTimeout = 2 * time.Second

// NewImpersonationEnder wires the ender.
func NewImpersonationEnder(uow pg.UnitOfWork, store impersonation.Store, events ImpersonationEventEnqueuer, now func() time.Time) ImpersonationEnder {
	if uow == nil || store == nil || events == nil || now == nil {
		panic("command: NewImpersonationEnder uow, store, events and now required")
	}
	return ImpersonationEnder{uow: uow, store: store, events: events, now: now}
}

// End ends the session id for why; ended=false when it was not live (already ended, by an END or
// another replica, or never there).
func (e ImpersonationEnder) End(ctx context.Context, id string, why impersonation.EndReason) (ended bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), implicitEndTimeout)
	defer cancel()
	err = e.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		sess, err := e.store.Remove(ctx, impersonation.ID(id), why)
		if errors.Is(err, impersonation.ErrSessionNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		event, err := sessionEvent(sess, sess.OperatorIsSuperUser())
		if err != nil {
			return err
		}
		event.EndReason = string(why)
		event.OccurredAtUTC = e.now().UTC()
		ended = true
		return e.events.EnqueueInTx(ctx, event)
	})
	if err != nil {
		return false, fmt.Errorf("impersonation_ended (%s): %w", why, err)
	}
	return ended, nil
}

// persist stores the session and writes its start event in one unit of work, failing closed (ADR
// 0087): if the event is not written, or the transaction does not commit, the session is taken back
// out of the store and no token leaves the command. The Postgres store joins the unit of work, so its
// row rolls back with it and the take-back finds nothing; a store outside the transaction is taken
// back, reason not_started.
func (h CreateImpersonationSessionHandler) persist(ctx context.Context, sess impersonation.Session, superUser bool) error {
	event, err := sessionEvent(sess, superUser)
	if err != nil {
		return fmt.Errorf("create_impersonation_session: %w", err)
	}
	stored := false
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := h.store.Add(ctx, sess); err != nil {
			return fmt.Errorf("persist: %w", err)
		}
		stored = true
		return h.events.EnqueueInTx(ctx, integrationevents.ImpersonationStartedV1{
			SessionID: event.SessionID, OperatorPersonID: event.OperatorPersonID, TargetTenantID: event.TargetTenantID,
			Reason: event.Reason, OperatorIsSuperUser: superUser, ExpiresAtUTC: sess.ExpiresAt(), OccurredAtUTC: sess.CreatedAt(),
		})
	})
	if err == nil {
		return nil
	}
	if stored {
		if _, rmErr := h.store.Remove(context.WithoutCancel(ctx), sess.ID(), impersonation.EndNotStarted); rmErr != nil && !errors.Is(rmErr, impersonation.ErrSessionNotFound) {
			err = errors.Join(err, fmt.Errorf("take the session back: %w", rmErr))
		}
	}
	return fmt.Errorf("create_impersonation_session: start event: %w", err)
}

// sessionEvent is the ids and reason of a session's events, parsed once.
func sessionEvent(sess impersonation.Session, superUser bool) (integrationevents.ImpersonationEndedV1, error) {
	id, err := uuid.Parse(string(sess.ID()))
	if err != nil {
		return integrationevents.ImpersonationEndedV1{}, fmt.Errorf("session id: %w", err)
	}
	op, err := uuid.Parse(sess.OperatorID())
	if err != nil {
		return integrationevents.ImpersonationEndedV1{}, fmt.Errorf("operator id: %w", err)
	}
	tn, err := uuid.Parse(sess.TargetTenantID())
	if err != nil {
		return integrationevents.ImpersonationEndedV1{}, fmt.Errorf("target tenant id: %w", err)
	}
	return integrationevents.ImpersonationEndedV1{
		SessionID: id, OperatorPersonID: op, TargetTenantID: tn, Reason: sess.Reason(), OperatorIsSuperUser: superUser,
	}, nil
}
