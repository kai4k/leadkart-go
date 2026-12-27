package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// MFA reset reason bounds, in characters.
const (
	MinMfaResetReason = 10
	MaxMfaResetReason = 500
)

// revokeReasonMfaReset is the stable label of the stamps and sessions an MFA reset ends.
const revokeReasonMfaReset = "mfa_reset"

// ErrMfaResetReason refuses a reset whose reason is not 10 to 500 characters (422 on reason).
var ErrMfaResetReason = errors.New("mfa reset: a reason of 10 to 500 characters is required")

// ErrMfaNotEnrolled refuses a reset of a person who holds no factor (409 mfa_not_enrolled).
var ErrMfaNotEnrolled = errors.New("mfa reset: the person holds no second factor")

// MfaResetCommand is LeadKart staff resetting person PersonID's second factor, for Reason.
type MfaResetCommand struct {
	PersonID person.ID
	Reason   string
	Actor    authority.Actor
	// StepUpAt is the operator's last step-up (their token's step_up_at; zero: none).
	StepUpAt time.Time
}

// MfaResetHandler is POST /platform/persons/{personId}/mfa-resets (a lost phone): in ONE platform
// transaction, under the staff credential guard (staff, never on oneself, LeadKart staff by a super
// user only, ADR 0078; the operator stepped up in the last [mfa.StepUpFreshFor] when the gate asks,
// review sec2 M-9), the person's live factor, its codes and any pending replacement are revoked
// (without opening a secret), the count of wrong codes and the lock on them end (round 4), every login of
// theirs rotates its stamp and every session ends; [integrationevents.MfaResetV1] tells the person. The
// next sign-in enrols again where the mode asks. Lock order: person, factor, code count, logins, sessions.
type MfaResetHandler struct {
	staff    staffScope
	logins   login.Repository
	families refreshtoken.Repository
	factors  mfa.Repository
	codes    MfaCodeResetter
	events   MfaEventEnqueuer
	stepUp   StepUpGate
	now      func() time.Time
	newStamp func() person.SecurityStamp
}

// MfaCodeResetter takes a person's count of wrong codes and the lock on them back to zero, in the ambient
// transaction ([mfa.CodeCounts]).
type MfaCodeResetter interface {
	Reset(ctx context.Context, personID string) error
}

// NewMfaResetHandler wires the reset.
func NewMfaResetHandler(guard PersonChangeGuard, memberships membership.Repository, logins login.Repository,
	families refreshtoken.Repository, factors mfa.Repository, codes MfaCodeResetter, events MfaEventEnqueuer, now func() time.Time, newStamp func() person.SecurityStamp,
) MfaResetHandler {
	if memberships == nil || logins == nil || families == nil || factors == nil || codes == nil || events == nil || now == nil || newStamp == nil {
		panic("command: NewMfaResetHandler memberships, logins, families, factors, code counts, events, now and newStamp required")
	}
	return MfaResetHandler{staff: staffScope{memberships: memberships, guard: guard}, logins: logins,
		families: families, factors: factors, codes: codes, events: events, now: now, newStamp: newStamp}
}

// Handle resets. See [MfaResetHandler].
func (h MfaResetHandler) Handle(ctx context.Context, cmd MfaResetCommand) error {
	if cmd.PersonID.IsZero() {
		return ErrPersonNotFound
	}
	reason, err := mfaResetReason(cmd.Reason)
	if err != nil {
		return err
	}
	if !cmd.Actor.IsPlatformOperator() && !cmd.Actor.IsSuperUser() {
		return authority.ErrNoAuthority
	}
	if _, err := h.staff.decide(ctx, cmd.Actor, cmd.PersonID); err != nil {
		return fmt.Errorf("mfa_reset: %w", err)
	}
	by := cmd.Actor.OperatorPersonID()
	now := h.now()
	// The operator steps up first, as for impersonation (review sec2 M-9): a stolen operator session
	// alone cannot reset a staff member's factor and sign in as them.
	if err := h.stepUp.refuses(ctx, by.String(), cmd.StepUpAt, now); err != nil {
		return err
	}
	err = h.staff.run(ctx, cmd.Actor, cmd.PersonID, func(ctx context.Context, held []*membership.Membership) error {
		_, err := h.reset(ctx, cmd.PersonID, reason, by, held, now)
		return err
	})
	if err != nil {
		return fmt.Errorf("mfa_reset: %w", err)
	}
	return nil
}

func mfaResetReason(raw string) (string, error) {
	reason := strings.TrimSpace(raw)
	if n := utf8.RuneCountInString(reason); n < MinMfaResetReason || n > MaxMfaResetReason {
		return "", ErrMfaResetReason
	}
	return reason, nil
}

// reset is what every reset does, in the caller's transaction and under its person guard, once the caller
// decided it may: see [MfaResetHandler]. by is the staff member, empty for [MfaServerResetHandler]. It
// answers the factor that was live.
func (h MfaResetHandler) reset(ctx context.Context, who person.ID, reason string, by person.ID, current []*membership.Membership, now time.Time) (mfa.ID, error) {
	factorID, err := h.revokeFactor(ctx, who, reason, by, now)
	if err != nil {
		return "", err
	}
	if err := h.codes.Reset(ctx, who.String()); err != nil {
		return "", fmt.Errorf("reset the code count: %w", err)
	}
	for _, m := range current {
		if err := h.logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
			return true, l.RotateSecurityStamp(revokeReasonMfaReset, h.newStamp(), now)
		}); err != nil {
			return "", fmt.Errorf("rotate a login: %w", err)
		}
	}
	if err := revokeFamilies(ctx, h.families, who, "", revokeReasonMfaReset, now); err != nil {
		return "", err
	}
	return factorID, h.announce(ctx, who, factorID, by, current, now)
}

func (h MfaResetHandler) revokeFactor(ctx context.Context, who person.ID, reason string, by person.ID, now time.Time) (mfa.ID, error) {
	live, err := h.factors.GetLive(ctx, who.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
		return "", ErrMfaNotEnrolled
	case err != nil:
		return "", fmt.Errorf("read the factor: %w", err)
	}
	if err := h.revokeOne(ctx, live.ID(), reason, by, now); err != nil {
		return "", err
	}
	// A pending replacement goes with it: the next sign-in enrols afresh.
	pending, err := h.factors.GetPending(ctx, who.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
	case err != nil:
		return "", fmt.Errorf("read the pending factor: %w", err)
	default:
		if err := h.revokeOne(ctx, pending.ID(), reason, by, now); err != nil {
			return "", err
		}
	}
	return live.ID(), nil
}

// revokeOne revokes factor id; never opening its secret, so a factor whose key is gone still resets
// (review sec1 I2).
func (h MfaResetHandler) revokeOne(ctx context.Context, id mfa.ID, reason string, by person.ID, now time.Time) error {
	err := h.factors.UpdateByID(ctx, id, func(f *mfa.Factor) (bool, error) {
		if by.IsZero() {
			return true, f.RevokeOnServer(reason, now)
		}
		return true, f.Revoke(reason, by.String(), now)
	})
	if errors.Is(err, mfa.ErrRevoked) {
		return ErrMfaNotEnrolled
	}
	if err != nil {
		return fmt.Errorf("revoke the factor: %w", err)
	}
	return nil
}

func (h MfaResetHandler) announce(ctx context.Context, who person.ID, factorID mfa.ID, by person.ID, current []*membership.Membership, now time.Time) error {
	pid, fid, err := mfaEventIDs(who.String(), factorID)
	if err != nil {
		return err
	}
	var byID uuid.UUID
	if !by.IsZero() {
		if byID, err = uuid.Parse(by.String()); err != nil {
			return fmt.Errorf("mfa reset event: by: %w", err)
		}
	}
	evt := integrationevents.MfaResetV1{PersonID: pid, FactorID: fid, ByPersonID: byID, OccurredAtUTC: now.UTC()}
	if active := activeOf(current); len(active) > 0 {
		first := firstByTenant(active)
		evt.NotifyTenantID, evt.NotifyMembershipID = first.TenantID().String(), first.ID().String()
	}
	if err := h.events.EnqueueInTx(ctx, evt); err != nil {
		return fmt.Errorf("mfa reset event: %w", err)
	}
	return nil
}

// WithStepUp makes the reset ask the operator for a step-up in the last [mfa.StepUpFreshFor] (the
// zero gate asks nobody: unit tests of the reset alone).
func (h MfaResetHandler) WithStepUp(g StepUpGate) MfaResetHandler {
	h.stepUp = g
	return h
}
