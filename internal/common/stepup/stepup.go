// Package stepup holds the staff two-step windows (how fresh a step-up must be and how long it lasts),
// shared by the request gate and Identity's MFA domain.
package stepup

import "time"

// Step-up windows of the staff two-step sign-in (spec call 9): a step-up is a second-factor code
// given again inside a signed-in session.
const (
	// StepUpFreshFor is how recent a step-up must be to start impersonation, to enrol a new factor
	// in place of one held or to replace the recovery codes.
	StepUpFreshFor = 5 * time.Minute
	// StepUpLastsFor is how long a step-up keeps an operator's requests into another company open,
	// so a scope outlives no shift.
	StepUpLastsFor = 8 * time.Hour
)

// SteppedUpWithin reports whether a step-up at at is still inside window at now (zero at: none).
func SteppedUpWithin(at, now time.Time, window time.Duration) bool {
	return !at.IsZero() && now.Sub(at) < window
}
