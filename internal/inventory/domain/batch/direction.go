package batch

import (
	"errors"
	"fmt"
)

// Direction is the way a stock adjustment (a count correction, C-6) moves a batch: up adds the
// quantity, down takes it away. Only [MovementAdjustment] has one; every other type's sign is fixed by
// the type. The value object owns the rule once (RG2-M13): the command enforces it, the port maps its
// typed refusals, the read side derives it from the ledger's sign.
type Direction string

// Wire-stable values of a movement's `direction`.
const (
	DirectionUp   Direction = "up"
	DirectionDown Direction = "down"
)

// The refusals of [Direction.CheckFor]; each also matches [ErrInvalid].
var (
	ErrDirectionRequired   = errors.New("batch: an adjustment needs a direction: up or down")
	ErrDirectionInvalid    = errors.New("batch: direction must be up or down")
	ErrDirectionNotAllowed = errors.New("batch: a direction is for adjustments only")
)

// CheckFor reports whether d is allowed on a movement of type t: required and up or down for an
// adjustment, absent for every other type.
func (d Direction) CheckFor(t MovementType) error {
	switch {
	case t == MovementAdjustment && d == "":
		return fmt.Errorf("%w: %w", ErrInvalid, ErrDirectionRequired)
	case t == MovementAdjustment && d != DirectionUp && d != DirectionDown:
		return fmt.Errorf("%w: %w (got %q)", ErrInvalid, ErrDirectionInvalid, string(d))
	case t != MovementAdjustment && d != "":
		return fmt.Errorf("%w: %w (type %s)", ErrInvalid, ErrDirectionNotAllowed, t)
	}
	return nil
}

// Signed is the quantity a movement of direction d applies: the magnitude, negated for a count down.
func (d Direction) Signed(magnitude int64) int64 {
	if d == DirectionDown {
		return -magnitude
	}
	return magnitude
}

// DirectionOfLedger is the direction an adjustment row moved its batch, read off the sign of its
// ledger quantity; "" for every other type.
func DirectionOfLedger(t MovementType, signedQuantity int64) Direction {
	if t != MovementAdjustment {
		return ""
	}
	if signedQuantity < 0 {
		return DirectionDown
	}
	return DirectionUp
}
