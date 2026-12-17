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
}

// MfaResetHandler is POST /platform/persons/{personId}/mfa-resets (a lost phone): in ONE platform
// transaction, under the staff credential guard (staff, never on oneself, LeadKart staff by a super
// user only, ADR 0078), the person's live factor and its codes are revoked, every login of theirs
// rotates its stamp and every session ends; [integrationevents.MfaResetV1] tells the person. The
// next sign-in enrols again where the mode asks. Lock order: person, factor, logins, sessions.
type MfaResetHandler struct {
	staff    staffScope
	logins   login.Repository
	families refreshtoken.Repository
	factors  mfa.Repository
	events   MfaEventEnqueuer
	now      func() time.Time
}

// NewMfaResetHandler wires the reset.
func NewMfaResetHandler(guard PersonChangeGuard, memberships membership.Repository, logins login.Repository,
	families refreshtoken.Repository, factors mfa.Repository, events MfaEventEnqueuer, now func() time.Time,
) MfaResetHandler {
	if memberships == nil || logins == nil || families == nil || factors == nil || events == nil || now == nil {
		panic("command: NewMfaResetHandler memberships, logins, families, factors, events and now required")
	}
	return MfaResetHandler{staff: staffScope{memberships: memberships, guard: guard}, logins: logins,
		families: families, factors: factors, events: events, now: now}
}

// Handle resets. See [MfaResetHandler].
func (h MfaResetHandler) Handle(ctx context.Context, cmd MfaResetCommand) error {
	if cmd.PersonID.IsZero() {
		return ErrPersonNotFound
	}
	reason := strings.TrimSpace(cmd.Reason)
	if n := utf8.RuneCountInString(reason); n < MinMfaResetReason || n > MaxMfaResetReason {
		return ErrMfaResetReason
	}
	if !cmd.Actor.IsPlatformOperator() && !cmd.Actor.IsSuperUser() {
		return authority.ErrNoAuthority
	}
	current, err := h.staff.decide(ctx, cmd.Actor, cmd.PersonID)
	if err != nil {
		return fmt.Errorf("mfa_reset: %w", err)
	}
	by := cmd.Actor.OperatorPersonID()
	now := h.now()
	err = h.staff.run(ctx, cmd.Actor, cmd.PersonID, func(ctx context.Context) error {
		factorID, err := h.revokeFactor(ctx, cmd.PersonID, reason, by.String(), now)
		if err != nil {
			return err
		}
		for _, m := range current {
			if err := h.logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
				return true, l.RotateSecurityStamp(revokeReasonMfaReset, now)
			}); err != nil {
				return fmt.Errorf("rotate a login: %w", err)
			}
		}
		if err := revokeFamilies(ctx, h.families, cmd.PersonID, "", revokeReasonMfaReset, now); err != nil {
			return err
		}
		return h.announce(ctx, cmd.PersonID, factorID, by, current, now)
	})
	if err != nil {
		return fmt.Errorf("mfa_reset: %w", err)
	}
	return nil
}

func (h MfaResetHandler) revokeFactor(ctx context.Context, who person.ID, reason, by string, now time.Time) (string, error) {
	live, err := h.factors.GetLive(ctx, who.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
		return "", ErrMfaNotEnrolled
	case err != nil:
		return "", fmt.Errorf("read the factor: %w", err)
	}
	err = h.factors.UpdateByID(ctx, live.ID(), func(f *mfa.Factor) (bool, error) {
		return true, f.Revoke(reason, by, now)
	})
	if errors.Is(err, mfa.ErrRevoked) {
		return "", ErrMfaNotEnrolled
	}
	if err != nil {
		return "", fmt.Errorf("revoke the factor: %w", err)
	}
	return live.ID(), nil
}

func (h MfaResetHandler) announce(ctx context.Context, who person.ID, factorID string, by person.ID, current []*membership.Membership, now time.Time) error {
	pid, fid, err := mfaEventIDs(who.String(), factorID)
	if err != nil {
		return err
	}
	byID, err := uuid.Parse(by.String())
	if err != nil {
		return fmt.Errorf("mfa reset event: by: %w", err)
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
