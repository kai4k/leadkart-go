package mfa

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/stepup"
)

// Step-up windows of the staff two-step sign-in (spec call 9); defined in the shared kernel
// (common/stepup) because authn reads the same windows.
const (
	StepUpFreshFor = stepup.StepUpFreshFor
	StepUpLastsFor = stepup.StepUpLastsFor
)

// SteppedUpWithin reports whether a step-up at at is still inside window at now (zero at: none).
func SteppedUpWithin(at, now time.Time, window time.Duration) bool {
	return stepup.SteppedUpWithin(at, now, window)
}
