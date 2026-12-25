package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// WithPasswordVerifier swaps the password verifier so tests can count and
// inspect hash operations (timing parity is asserted structurally: the same
// number of verifies per failure branch, never a wall-clock threshold).
func (h LoginHandler) WithPasswordVerifier(verify func(password, encoded string) error) LoginHandler {
	h.verify = func(_ context.Context, password, encoded string) error { return verify(password, encoded) }
	return h
}

// WithPasswordVerifier swaps the current-password verifier so a test can run a
// competing writer between the verify and the write.
func (h ChangePasswordHandler) WithPasswordVerifier(verify func(password, encoded string) error) ChangePasswordHandler {
	h.verify = func(_ context.Context, password, encoded string) error { return verify(password, encoded) }
	return h
}

// HandoverReason is the reason every row of a hand-over carries (LVR-I2), for the tests.
var HandoverReason = handoverReason

// WithGateAcquire swaps the slot acquisition so a test can refuse an attempt
// before it is registered, the way a saturated gate or a gone request does.
func (h LoginHandler) WithGateAcquire(acquire func(ctx context.Context) (func(), error)) LoginHandler {
	h.acquire = acquire
	return h
}

// SignInVerifyFloor is K, the fewest Argon2id verifies a sign-in attempt runs, for the tests.
const SignInVerifyFloor = signInVerifyFloor

// SpendAttempt reaches the budget check every password handler shares, for the tests.
func SpendAttempt(l AttemptLimiter, key string) error { return spendAttempt(l, key) }

// WithLoginsForTest swaps the login repository, so a test can watch the order its rows are locked in.
func (h LoginHandler) WithLoginsForTest(r login.Repository) LoginHandler {
	h.logins = r
	return h
}

// WithPersonsForTest swaps the person repository, so a test can watch when its row is locked.
func (h LoginHandler) WithPersonsForTest(r person.Repository) LoginHandler {
	h.persons = r
	return h
}
