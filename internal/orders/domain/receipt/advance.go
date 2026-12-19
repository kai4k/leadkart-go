package receipt

import (
	"errors"
	"fmt"
)

// ErrBelowAdvance is a token receipt of less than the advance its order owes. Map to HTTP 422 below_advance on
// amount_paise; [BelowAdvanceError] carries the amount due.
var ErrBelowAdvance = errors.New("receipt: the token is below the advance due")

// BelowAdvanceError is [ErrBelowAdvance] with the advance due.
type BelowAdvanceError struct{ RequiredPaise int64 }

func (e *BelowAdvanceError) Error() string {
	return fmt.Sprintf("%v of %d paise", ErrBelowAdvance, e.RequiredPaise)
}

// Unwrap makes errors.Is match [ErrBelowAdvance].
func (e *BelowAdvanceError) Unwrap() error { return ErrBelowAdvance }
