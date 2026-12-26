package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// MfaServerResetCommand resets the second factor of the person whose sign-in email is Email, for Reason
// (the bounds of [MfaResetCommand]).
type MfaServerResetCommand struct {
	Email  email.Address
	Reason string
}

// MfaServerReset is what a server reset did: whose factor ended, which one, and how many logins rotated
// their stamp.
type MfaServerReset struct {
	PersonID person.ID
	Name     string // the display name, so the operator sees whom the email was
	FactorID string
	Logins   int
}

// MfaServerResetRecord is the audit row of a server reset.
type MfaServerResetRecord struct {
	PersonID, FactorID, Reason string
	At                         time.Time
}

// MfaServerResetAuditor writes r as a row with no person as its actor, in the ambient transaction.
type MfaServerResetAuditor interface {
	RecordMfaServerReset(ctx context.Context, r MfaServerResetRecord) error
}

// MfaServerResetHandler is the way back for a person nobody can reset through the API: a sole super user who
// lost the phone and the recovery codes (round 5, F2). It does exactly what [MfaResetHandler] does, through
// it, and writes its audit row in the same transaction. It asks for NO authority: whoever holds the
// database's credentials already has it. cmd/mfa-reset is its one caller; never wire it to a route.
type MfaServerResetHandler struct {
	reset   MfaResetHandler
	persons person.Repository
	audit   MfaServerResetAuditor
}

// NewMfaServerResetHandler wires the server reset over the staff reset.
func NewMfaServerResetHandler(reset MfaResetHandler, persons person.Repository, audit MfaServerResetAuditor) MfaServerResetHandler {
	if persons == nil || audit == nil {
		panic("command: NewMfaServerResetHandler persons and audit required")
	}
	return MfaServerResetHandler{reset: reset, persons: persons, audit: audit}
}

// Handle resets. See [MfaServerResetHandler].
func (h MfaServerResetHandler) Handle(ctx context.Context, cmd MfaServerResetCommand) (MfaServerReset, error) {
	reason, err := mfaResetReason(cmd.Reason)
	if err != nil {
		return MfaServerReset{}, err
	}
	p, err := h.persons.GetByEmail(ctx, cmd.Email)
	if errors.Is(err, person.ErrNotFound) {
		return MfaServerReset{}, ErrPersonNotFound
	}
	if err != nil {
		return MfaServerReset{}, fmt.Errorf("mfa_server_reset: read the person: %w", err)
	}
	var (
		done    = MfaServerReset{PersonID: p.ID(), Name: p.DisplayName()}
		current []*membership.Membership // the ones the guard holds (it reads them again when they changed)
	)
	err = h.reset.staff.guard.RunStaffCredentialChange(ctx, p.ID(), func(held []*membership.Membership) error {
		current = held
		return nil
	}, func(ctx context.Context) error {
		now := h.reset.now()
		factorID, err := h.reset.reset(ctx, p.ID(), reason, "", current, now)
		if err != nil {
			return err
		}
		done.FactorID, done.Logins = string(factorID), len(current)
		return h.audit.RecordMfaServerReset(ctx, MfaServerResetRecord{PersonID: p.ID().String(), FactorID: string(factorID), Reason: reason, At: now})
	})
	if err != nil {
		return MfaServerReset{}, fmt.Errorf("mfa_server_reset: %w", err)
	}
	return done, nil
}
