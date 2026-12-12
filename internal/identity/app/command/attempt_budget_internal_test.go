package command

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
)

// A budget that was never wired refuses (re-review 5 M1): nil never means unlimited, whatever
// shape a handler was built in.
func TestSpendAttempt_ANilBudgetRefuses(t *testing.T) {
	t.Parallel()
	err := spendAttempt(nil, "any-key")
	if err == nil {
		t.Fatal("a nil budget let the attempt through: a missing limiter is an unlimited route")
	}
	var tooMany *signin.TooManyAttemptsError
	if errors.As(err, &tooMany) {
		t.Fatalf("a missing budget is a wiring fault, not a client's 429: %v", err)
	}
}
