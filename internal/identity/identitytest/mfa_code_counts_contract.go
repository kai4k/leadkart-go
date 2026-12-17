package identitytest

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// codeStep is one step of a replayed sequence: wait, then register a code, or clear (own: with the lock the
// last registration set) or reset the count.
type codeStep struct {
	wait time.Duration
	do   string
}

func codeSteps(n int, wait time.Duration) []codeStep {
	out := make([]codeStep, n)
	for i := range out {
		out[i] = codeStep{wait: wait, do: "code"}
	}
	return out
}

// MfaCodeCountsContract is the behaviour every [mfa.CodeCounts] shares (round 4): each sequence is replayed
// through the store and through the domain's own rule ([mfa.CodeCount]), which must agree after every step, so
// the statement and the aggregate cannot drift apart. newPerson answers a person the store can count for.
// Concurrency is pinned on Postgres alone.
func MfaCodeCountsContract(t *testing.T, counts mfa.CodeCounts, newPerson func(*testing.T) string) {
	t.Helper()
	day := mfa.CodeLockPolicy{PerLock: 3, Locks: []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute}}
	join := func(steps ...[]codeStep) []codeStep {
		var out []codeStep
		for _, s := range steps {
			out = append(out, s...)
		}
		return out
	}
	for _, c := range []struct {
		name   string
		policy mfa.CodeLockPolicy
		steps  []codeStep
	}{
		{"nine, the window waited out, then the tenth", mfa.StandardCodeLockPolicy(), join(codeSteps(9, time.Second), codeSteps(3, 16*time.Minute))},
		{"a hundred codes, each the moment a lock could be over", mfa.StandardCodeLockPolicy(), codeSteps(100, 15*time.Minute)},
		{"a code at the very end of a lock", day, join(codeSteps(3, 0), codeSteps(1, time.Minute-time.Microsecond), codeSteps(1, time.Microsecond))},
		{"codes while locked are not counted", day, join(codeSteps(9, time.Second), codeSteps(3, time.Minute))},
		{"every lock after the last listed is as long as it", day, codeSteps(40, 5*time.Minute)},
		{"a clear between locks", day, join(codeSteps(5, 2*time.Minute), []codeStep{{do: "clear"}}, codeSteps(4, time.Second))},
		{"another attempt's clear leaves the lock", day, join(codeSteps(3, time.Second), []codeStep{{do: "clear"}}, codeSteps(1, time.Minute))},
		{"the locking attempt's own clear lifts it", day, join(codeSteps(6, 2*time.Minute), []codeStep{{do: "clear own"}}, codeSteps(3, time.Second))},
		{"a clear once the lock is over", day, join(codeSteps(3, time.Second), []codeStep{{wait: time.Minute, do: "clear"}}, codeSteps(1, 0))},
		{"a reset whatever stands", day, join(codeSteps(3, time.Second), []codeStep{{do: "reset"}}, codeSteps(3, time.Second))},
	} {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — the cases share one store
			replayCodes(t, counts, newPerson(t), c.policy, c.steps)
		})
	}
	t.Run("one person's count is not another's", func(t *testing.T) { // arch-test:serial — the cases share one store
		a, b := newPerson(t), newPerson(t)
		replayCodes(t, counts, a, day, codeSteps(3, 0))
		if got, err := counts.Get(t.Context(), b); err != nil || got != (mfa.CodeCount{}) {
			t.Fatalf("the other person's count: %+v (%v), want zero", got, err)
		}
	})
}

func replayCodes(t *testing.T, counts mfa.CodeCounts, person string, p mfa.CodeLockPolicy, steps []codeStep) {
	t.Helper()
	now := mfaContractNow
	var want mfa.CodeCount
	var last mfa.CodeAttempt
	for i, s := range steps {
		now = now.Add(s.wait)
		switch s.do {
		case "code":
			a := want.Register(p, now)
			got, err := counts.Register(t.Context(), person, p, now)
			if err != nil || got.Counted != a.Counted || got.Failed != a.Failed || !got.LockedUntil.Equal(a.LockedUntil) {
				t.Fatalf("step %d: registered %+v (%v), the domain says %+v", i+1, got, err, a)
			}
			want, last = mfa.CodeCount{Failed: a.Failed, LockedUntil: a.LockedUntil}, got
		case "clear", "clear own":
			var own time.Time
			if s.do == "clear own" {
				own = last.OwnLock()
			}
			ok := want.ClearableBy(own, now)
			was, cleared, err := counts.Clear(t.Context(), person, own, now)
			if err != nil || cleared != ok || was.Failed != want.Failed || !was.LockedUntil.Equal(want.LockedUntil) {
				t.Fatalf("step %d: cleared %v, the count was %+v (%v); the domain says %v of %+v", i+1, cleared, was, err, ok, want)
			}
			if ok {
				want = mfa.CodeCount{}
			}
		case "reset":
			if err := counts.Reset(t.Context(), person); err != nil {
				t.Fatalf("step %d: %v", i+1, err)
			}
			want = mfa.CodeCount{}
		}
		got, err := counts.Get(t.Context(), person)
		if err != nil || got.Failed != want.Failed || !got.LockedUntil.Equal(want.LockedUntil) {
			t.Fatalf("after step %d: stored %+v (%v), the domain says %+v", i+1, got, err, want)
		}
	}
}
