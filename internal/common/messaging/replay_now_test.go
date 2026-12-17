package messaging

import (
	"errors"
	"testing"
	"time"
)

// Round 3, N-1: ReplayNow is on-call's way to deliver a replay-safe handler's dead letter again whatever the
// reason it failed for. It never delivers another handler's, and asks for both names.
func TestDeadLetterReplayer_ReplayNowRefusesWhatIsNotReplaySafe(t *testing.T) {
	t.Parallel()
	r := &DeadLetterReplayer{replaySafe: []string{"safe.Handler"}} // no pool: the refusal reads nothing
	if _, err := r.ReplayNow(t.Context(), time.Now(), "other.Handler", "m-1"); !errors.Is(err, ErrNotReplaySafe) {
		t.Fatalf("a handler not marked replay-safe: %v, want ErrNotReplaySafe", err)
	}
	if _, err := r.ReplayNow(t.Context(), time.Now(), "", "m-1"); !errors.Is(err, ErrNotReplaySafe) {
		t.Fatalf("no handler named: %v, want ErrNotReplaySafe", err)
	}
	if _, err := r.ReplayNow(t.Context(), time.Now(), "safe.Handler", ""); err == nil || errors.Is(err, ErrNotReplaySafe) {
		t.Fatalf("no message id: %v, want a plain refusal", err)
	}
}
