package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// ----- RevokeSessionCommand -------------------------------------------------

// RevokeSessionCommand revokes ONE refresh-token family by ID. Used by
// `DELETE /api/v1/auth/sessions/{familyId}` — the per-session "sign me
// out of THAT device" UI per Auth0 / Okta / GitHub session-management
// canon.
//
// PersonID is the verified caller from the JWT Subject claim. The
// handler enforces ownership: a Person can only revoke families that
// belong to them. Cross-Person revocation is a 404 (NOT 403 — defeats
// family-id enumeration).
type RevokeSessionCommand struct {
	PersonID person.ID
	FamilyID refreshtoken.FamilyID
	Reason   string // optional audit reason; defaults to "user_revoked"
}

// ErrSessionNotFound surfaces when the FamilyID doesn't exist OR
// belongs to a different Person. Both collapse to one error per
// `security.md` enumeration-safety rule. The caller's OWN family that is
// already revoked is NOT an error: revoking it again is an idempotent no-op
// (HTTP 204).
var ErrSessionNotFound = errors.New("revoke_session: session not found")

// RevokeSessionHandler revokes a single family. When it is the caller's current
// session, the same transaction ends that session (review PSR-M3), so its access
// token is refused at once.
type RevokeSessionHandler struct {
	families refreshtoken.Repository
	sessions sessionEnder
	now      func() time.Time
}

// NewRevokeSessionHandler wires the handler. `now` is the explicit time
// source per the clock-injection refactor. `now` is required.
func NewRevokeSessionHandler(families refreshtoken.Repository, persons person.Repository, uow pg.UnitOfWork, now func() time.Time) RevokeSessionHandler {
	if families == nil {
		panic("command: NewRevokeSessionHandler families repository required")
	}
	if now == nil {
		panic("command: NewRevokeSessionHandler now required")
	}
	return RevokeSessionHandler{families: families, sessions: newSessionEnder(persons, uow, "NewRevokeSessionHandler"), now: now}
}

// Handle runs the revoke flow.
func (h RevokeSessionHandler) Handle(ctx context.Context, cmd RevokeSessionCommand) error {
	if cmd.PersonID.IsZero() {
		return errors.New("revoke_session: person id required")
	}
	if cmd.FamilyID.IsZero() {
		return errors.New("revoke_session: family id required")
	}
	reason := cmd.Reason
	if reason == "" {
		reason = "user_revoked"
	}
	now := h.now()

	// The session is ended only together with the revoke: a family of another person
	// (ErrSessionNotFound) rolls the whole transaction back.
	this := person.SessionID(cmd.FamilyID)
	err := h.sessions.signOut(ctx, cmd.PersonID, now,
		func(current person.SessionID) bool { return current == this },
		func(ctx context.Context) error { return h.revoke(ctx, cmd, reason, now) })
	if err != nil {
		if errors.Is(err, refreshtoken.ErrNotFound) {
			return ErrSessionNotFound
		}
		if errors.Is(err, ErrSessionNotFound) {
			return ErrSessionNotFound
		}
		return fmt.Errorf("revoke_session: %w", err)
	}
	return nil
}

// revoke revokes the caller's own family cmd.FamilyID (idempotent when revoked).
func (h RevokeSessionHandler) revoke(ctx context.Context, cmd RevokeSessionCommand, reason string, now time.Time) error {
	return h.families.UpdateByID(ctx, cmd.FamilyID, func(f *refreshtoken.Family) (bool, error) {
		// Ownership gate: the caller's PersonID MUST match the family's.
		// Surface mismatch as ErrSessionNotFound to defeat enumeration —
		// an attacker probing FamilyIDs cannot distinguish "wrong owner"
		// from "doesn't exist".
		if f.PersonID() != cmd.PersonID {
			return false, ErrSessionNotFound
		}
		// Already revoked → idempotent no-op (no event, no commit).
		// Aligns with logout's idempotency contract.
		if f.IsRevoked() {
			return false, nil
		}
		if err := f.Revoke(reason, now); err != nil {
			return false, err
		}
		return true, nil
	})
}

// ----- RevokeAllSessionsCommand --------------------------------------------

// RevokeAllSessionsCommand revokes EVERY active family for the caller's
// PersonID. Used by `DELETE /api/v1/auth/sessions` — the "sign me out
// of EVERYTHING" UI surface (Auth0/Okta/GitHub canon).
//
// Optional ExceptFamilyID lets the caller keep ONE family alive
// (typically the current device's family — "sign me out of OTHER
// devices"). When ExceptFamilyID is zero, ALL families are revoked.
type RevokeAllSessionsCommand struct {
	PersonID       person.ID
	ExceptFamilyID refreshtoken.FamilyID // optional; zero = revoke all
	Reason         string                // optional; defaults to "user_revoked_all"
}

// RevokeAllSessionsResult reports how many families were revoked.
type RevokeAllSessionsResult struct {
	RevokedCount int
}

// RevokeAllSessionsHandler revokes the caller's active families. Unless the kept
// family is the current session, the same transaction ends the current session
// (review PSR-M3), so its access token is refused at once.
type RevokeAllSessionsHandler struct {
	families refreshtoken.Repository
	sessions sessionEnder
	now      func() time.Time
}

// NewRevokeAllSessionsHandler wires the handler. `now` is the explicit
// time source per the clock-injection refactor. `now` is required.
func NewRevokeAllSessionsHandler(families refreshtoken.Repository, persons person.Repository, uow pg.UnitOfWork, now func() time.Time) RevokeAllSessionsHandler {
	if families == nil {
		panic("command: NewRevokeAllSessionsHandler families repository required")
	}
	if now == nil {
		panic("command: NewRevokeAllSessionsHandler now required")
	}
	return RevokeAllSessionsHandler{families: families, sessions: newSessionEnder(persons, uow, "NewRevokeAllSessionsHandler"), now: now}
}

// Handle revokes all (or all-except-one) active families, in one transaction
// with the end of the current session: all of it lands or none of it.
func (h RevokeAllSessionsHandler) Handle(ctx context.Context, cmd RevokeAllSessionsCommand) (RevokeAllSessionsResult, error) {
	if cmd.PersonID.IsZero() {
		return RevokeAllSessionsResult{}, errors.New("revoke_all_sessions: person id required")
	}
	reason := cmd.Reason
	if reason == "" {
		reason = "user_revoked_all"
	}
	now := h.now()

	kept := person.SessionID(cmd.ExceptFamilyID)
	revoked := 0
	err := h.sessions.signOut(ctx, cmd.PersonID, now,
		func(current person.SessionID) bool { return current != kept },
		func(ctx context.Context) error {
			n, err := h.revokeAll(ctx, cmd, reason, now)
			revoked = n
			return err
		})
	if err != nil {
		return RevokeAllSessionsResult{}, err
	}
	return RevokeAllSessionsResult{RevokedCount: revoked}, nil
}

// revokeAll revokes every active family of the person but the kept one.
func (h RevokeAllSessionsHandler) revokeAll(ctx context.Context, cmd RevokeAllSessionsCommand, reason string, now time.Time) (int, error) {
	families, err := h.families.ListActiveForPerson(ctx, cmd.PersonID)
	if err != nil {
		return 0, fmt.Errorf("revoke_all_sessions: list: %w", err)
	}
	revoked := 0
	for _, f := range families {
		if !cmd.ExceptFamilyID.IsZero() && f.ID() == cmd.ExceptFamilyID {
			continue
		}
		fid := f.ID()
		uerr := h.families.UpdateByID(ctx, fid, func(loaded *refreshtoken.Family) (bool, error) {
			if loaded.IsRevoked() {
				return false, nil
			}
			if err := loaded.Revoke(reason, now); err != nil {
				return false, err
			}
			return true, nil
		})
		if uerr != nil {
			return revoked, fmt.Errorf("revoke_all_sessions: revoke %s: %w", fid, uerr)
		}
		revoked++
	}
	return revoked, nil
}
