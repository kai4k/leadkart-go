package mfa

import "context"

// LivenessHook is told, inside the write that did it, that personID's holding of a live factor
// changed (a first confirmation, a revocation, a replacement). The caller's hook decides when to act
// (the Postgres wiring evicts the person's cached session guard once the transaction commits).
type LivenessHook func(ctx context.Context, personID string)

// WithLivenessHook wraps r so that every write of a factor that changes whether its person holds a live
// factor runs hook (round 3, M-F): the one place every writer of the second factor goes through, so no
// writer can forget what a cache of "holds a second factor" must hear. Reads and writes that leave the
// person's liveness as it was (a TOTP step spent, codes replaced, a lock streak) run no hook.
func WithLivenessHook(r Repository, hook LivenessHook) Repository {
	if r == nil || hook == nil {
		panic("mfa: WithLivenessHook needs a repository and a hook")
	}
	return livenessRepository{Repository: r, hook: hook}
}

type livenessRepository struct {
	Repository
	hook LivenessHook
}

// Add runs the hook for a factor stored live (a pending one is not).
func (r livenessRepository) Add(ctx context.Context, f *Factor) error {
	if err := r.Repository.Add(ctx, f); err != nil {
		return err
	}
	if f.IsLive() {
		r.hook(ctx, f.PersonID())
	}
	return nil
}

// UpdateByID runs the hook when fn wrote a change of the factor's liveness.
func (r livenessRepository) UpdateByID(ctx context.Context, id string, fn func(f *Factor) (bool, error)) error {
	var person string
	var changed bool
	err := r.Repository.UpdateByID(ctx, id, func(f *Factor) (bool, error) {
		before := f.IsLive()
		write, err := fn(f)
		if write && err == nil && f.IsLive() != before {
			person, changed = f.PersonID(), true
		}
		return write, err
	})
	if err == nil && changed {
		r.hook(ctx, person)
	}
	return err
}
