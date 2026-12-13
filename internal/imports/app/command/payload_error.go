package command

import (
	"errors"
	"fmt"
)

// ErrPayloadInvalid is a retried payload that is not the kind's row: it does not decode strictly
// into the row, or it changes the row's source key.
var ErrPayloadInvalid = errors.New("imports: the payload is not the kind's row")

// The codes of a [*PayloadError] beside the shared ones (required, too_long, invalid_characters,
// invalid).
const (
	// CodeNotEditable: the edit changes the row's source key (ADR 0081: a valid key is never edited).
	CodeNotEditable = "not_editable"
	// CodeUnknownField: the payload carries a member the kind's row does not have.
	CodeUnknownField = "unknown_field"
)

// FieldPayload names the payload itself in a [*PayloadError] when no one member is at fault.
const FieldPayload = "payload"

// PayloadError is [ErrPayloadInvalid] naming the member at fault and why (its wire code).
type PayloadError struct {
	Field string
	Code  string
}

func (e *PayloadError) Error() string {
	return fmt.Sprintf("%s: %s: %s", ErrPayloadInvalid, e.Field, e.Code)
}

// Unwrap makes errors.Is(err, ErrPayloadInvalid) match.
func (e *PayloadError) Unwrap() error { return ErrPayloadInvalid }
