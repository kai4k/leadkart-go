package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// LogoutCommand carries the plaintext refresh-token to revoke. Same
// hash-lookup pattern as Refresh — token self-identifies.
type LogoutCommand struct {
	RefreshTokenPlain string
	Reason            string // e.g. "user-logout", "admin-revoke"
}

// LogoutHandler revokes a single refresh-token family. Idempotent:
// looking up an unknown hash OR an already-revoked family both succeed
// silently (the security-relevant goal is "this token can't be used
// again"; if it never could, success). The HTTP port returns 204.
//
// When the family is the person's current session, the same transaction ends that
// session first (review PSR-M3), so the signed-out access token is refused on its
// next request, not at its expiry.
type LogoutHandler struct {
	families refreshtoken.Repository
	sessions sessionEnder
	now      func() time.Time
}

// NewLogoutHandler wires the handler. `now` is the explicit time
// source per the clock-injection refactor — composition root wires
// `time.Now`. `now` is required.
func NewLogoutHandler(families refreshtoken.Repository, persons person.Repository, uow pg.UnitOfWork, now func() time.Time) LogoutHandler {
	if now == nil {
		panic("command: NewLogoutHandler now required")
	}
	return LogoutHandler{families: families, sessions: newSessionEnder(persons, uow, "NewLogoutHandler"), now: now}
}

// Handle revokes the family containing the presented token.
func (h LogoutHandler) Handle(ctx context.Context, cmd LogoutCommand) error {
	if len(cmd.RefreshTokenPlain) > refreshmint.MaxPresentedLen {
		// Longer than any token we mint: nothing to revoke, and not worth a hash.
		return nil
	}
	presentedHash, err := refreshtoken.NewTokenHash(refreshmint.HashOf(cmd.RefreshTokenPlain))
	if err != nil {
		// Malformed plaintext — treat as already-revoked-success.
		return nil
	}

	family, err := h.families.GetByTokenHash(ctx, presentedHash)
	if err != nil {
		if errors.Is(err, refreshtoken.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("logout: lookup family: %w", err)
	}

	reason := cmd.Reason
	if reason == "" {
		reason = "user-logout"
	}

	now := h.now()
	this := person.SessionID(family.ID())
	err = h.sessions.signOut(ctx, family.PersonID(), now,
		func(current person.SessionID) bool { return current == this },
		func(ctx context.Context) error {
			return h.families.UpdateByID(ctx, family.ID(), func(f *refreshtoken.Family) (bool, error) {
				return true, f.Revoke(reason, now)
			})
		})
	if err != nil {
		return fmt.Errorf("logout: persist revoke: %w", err)
	}
	return nil
}
