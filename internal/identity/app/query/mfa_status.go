package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// MfaStatusQuery asks for a person's second factor as Security and the capabilities show it.
// Platform says whether the caller's session is in LeadKart's own company (the staff mode applies).
type MfaStatusQuery struct {
	PersonID person.ID
	Platform bool
}

// MfaStatusView is a person's second factor: whether the mode requires one of them, whether they
// hold a confirmed one (since when) and how many recovery codes it still has.
type MfaStatusView struct {
	Required          bool
	Enrolled          bool
	ConfirmedAt       time.Time
	RecoveryCodesLeft int
}

// MfaFactorReader reads a person's live (unrevoked) factor, confirmed or not;
// [mfa.ErrFactorNotFound] when there is none. The MFA repository satisfies it.
type MfaFactorReader interface {
	GetLive(ctx context.Context, personID string) (*mfa.Factor, error)
}

// MfaStatusHandler reads a person's live factor.
type MfaStatusHandler struct {
	factors  MfaFactorReader
	required bool
}

// NewMfaStatusHandler wires the read; required is the staff mode (config Identity.StaffMfa).
func NewMfaStatusHandler(factors MfaFactorReader, required bool) MfaStatusHandler {
	if factors == nil {
		panic("query: NewMfaStatusHandler factors required")
	}
	return MfaStatusHandler{factors: factors, required: required}
}

// Handle answers the status. An unconfirmed factor is not enrolled.
func (h MfaStatusHandler) Handle(ctx context.Context, q MfaStatusQuery) (MfaStatusView, error) {
	out := MfaStatusView{Required: h.required && q.Platform}
	if h.factors == nil {
		return out, nil
	}
	f, err := h.factors.GetLive(ctx, q.PersonID.String())
	switch {
	case errors.Is(err, mfa.ErrFactorNotFound):
		return out, nil
	case err != nil:
		return MfaStatusView{}, fmt.Errorf("mfa status: %w", err)
	case !f.IsConfirmed():
		return out, nil
	}
	out.Enrolled, out.ConfirmedAt, out.RecoveryCodesLeft = true, f.ConfirmedAt(), f.RecoveryCodesLeft()
	return out, nil
}
