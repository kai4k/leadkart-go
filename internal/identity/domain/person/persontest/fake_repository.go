// Package persontest provides the in-memory FakeRepository implementing
// [person.Repository]. Used by app-layer handler tests + downstream
// integration scenarios that need a working person store without a
// Postgres dependency.
//
// TDL CANON (ThreeDotsLabs Wild Workouts + "Go with the Domain"):
//
//   - The fake lives in a sibling package <aggregate>test/, co-located
//     with the domain aggregate it implements an interface from. Same
//     visibility surface as the aggregate itself; no special test-side
//     plumbing.
//   - The fake is a FAITHFUL implementation of [person.Repository] —
//     not a mock-with-canned-responses. It honors every contract
//     guarantee: ErrNotFound on missing IDs / hashes / emails, the
//     globally-unique email constraint as [person.ErrEmailTaken] on
//     Add, GetByIDs returns a map keyed by input ID (NOT in input
//     order) with missing rows silently absent.
//   - Single-test-owner pattern: each test creates its OWN
//     FakeRepository via [NewFakeRepository] — no shared mutable state
//     across tests. t.Parallel is naturally safe because no two tests
//     share the same fake instance. This is TDL canon: fakes don't
//     need sync primitives because they're per-test, and putting sync
//     in domain-co-located test packages would trip
//     TestArch_NoGoroutinesInDomain (domain layer is concurrency-free
//     by design — Bryan Mills "Rethinking Concurrency Patterns").
//
// Why fakes, not mocks: per TDL "Go with the Domain" ch. 8, mocks
// couple the test to the call-pattern of the SUT (Subject Under Test);
// fakes couple to the CONTRACT. Refactoring the SUT to use the
// interface differently breaks mock-tests but leaves fake-tests
// green. The contract is the load-bearing thing.
package persontest

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// FakeRepository is the in-memory implementation of [person.Repository].
// Zero-value-NOT-usable — construct via [NewFakeRepository] so the
// internal maps are initialised. Single-test-owner: do NOT share one
// instance across tests; each test creates its own.
type FakeRepository struct {
	// rows is the Person index by ID. Persons are not row-level soft-
	// deleted; a person is only ever active or inactive. Reads do NOT
	// filter inactive rows — the aggregate exposes that state and callers decide.
	rows map[person.ID]*person.Person

	// emails is the email → person.ID index for ErrEmailTaken
	// enforcement. Mirrors the SQL unique constraint on persons.email
	// (globally unique per database.md canon).
	emails map[string]person.ID
}

// NewFakeRepository returns an empty in-memory person repository.
// Single-test-owner — each test should construct its own instance;
// do NOT share one fake across parallel tests (no internal sync).
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{
		rows:   make(map[person.ID]*person.Person),
		emails: make(map[string]person.ID),
	}
}

// Compile-time interface conformance gate. Drift in
// [person.Repository] (a method renamed, signature changed) breaks at
// build time before any test runs.
var _ person.Repository = (*FakeRepository)(nil)

// Add persists a brand-new Person. Returns [person.ErrEmailTaken] if a
// Person with the same email already exists (mirrors the SQL adapter's
// unique-constraint translation).
func (f *FakeRepository) Add(_ context.Context, p *person.Person) error {

	if _, taken := f.emails[p.Email().String()]; taken {
		return person.ErrEmailTaken
	}
	f.rows[p.ID()] = p
	f.emails[p.Email().String()] = p.ID()
	return nil
}

// AddMany persists brand-new Persons all or nothing: an email already held, or held twice in
// the batch, is [person.ErrEmailTaken] and nothing is stored (the statement's unique violation).
func (f *FakeRepository) AddMany(_ context.Context, ps []*person.Person) error {
	seen := make(map[string]struct{}, len(ps))
	for _, p := range ps {
		key := p.Email().String()
		if _, taken := f.emails[key]; taken {
			return person.ErrEmailTaken
		}
		if _, dup := seen[key]; dup {
			return person.ErrEmailTaken
		}
		seen[key] = struct{}{}
	}
	for _, p := range ps {
		f.rows[p.ID()] = p
		f.emails[p.Email().String()] = p.ID()
	}
	return nil
}

// UpdateByID loads, mutates via updateFn, persists. Returns
// [person.ErrNotFound] if the Person doesn't exist.
//
// On (false, nil) or a closure error, the in-memory aggregate is rolled
// back to its pre-call state — mirroring the pg adapter, which only
// writes when the closure returns (true, nil). Without this, a closure
// that mutates then aborts would leak the mutation in the fake but not in
// production, giving false-green tests.
//
// Re-keys the emails index if a committed mutation changed the email
// (an email change) so subsequent GetByEmail lookups resolve to the new
// address; an address another person holds is refused with
// [person.ErrEmailTaken] and rolled back, like the unique index.
func (f *FakeRepository) UpdateByID(_ context.Context, id person.ID, updateFn func(*person.Person) (bool, error)) error {

	p, ok := f.rows[id]
	if !ok {
		return person.ErrNotFound
	}
	snapshot := *p // value copy of all fields (scalars/VOs + slice headers)
	commit, err := updateFn(p)
	if err != nil {
		*p = snapshot // roll back — closure error = no persist
		return err
	}
	if !commit {
		*p = snapshot // roll back — mirror the adapter's no-persist branch
		return nil
	}
	if other, taken := f.emails[p.Email().String()]; taken && other != id {
		*p = snapshot
		return person.ErrEmailTaken
	}
	// Refresh the emails index in case the email rotated.
	for k, kID := range f.emails {
		if kID == id {
			delete(f.emails, k)
			break
		}
	}
	f.emails[p.Email().String()] = id
	return nil
}

// UpdateAfterFailedLogin applies the aggregate's own lockout policy to the stored
// person and reports the outcome, the in-memory twin of the adapter's atomic
// statement (an integration parity test pins the two together).
func (f *FakeRepository) UpdateAfterFailedLogin(_ context.Context, id person.ID, now time.Time) (person.LockoutOutcome, error) {
	p, ok := f.rows[id]
	if !ok {
		return person.LockoutOutcome{}, person.ErrNotFound
	}
	wasLocked := p.IsLocked(now)
	p.RegisterFailedLogin(now)
	return person.LockoutOutcome{
		FailedCount: p.FailedLoginCount(),
		LockedUntil: p.LockedUntil(),
		JustLocked:  !wasLocked && p.IsLocked(now),
	}, nil
}

// UpdateAfterSuccessfulLogin applies the aggregate's own success rule, refusing to
// clear a lock in force: the in-memory twin of the adapter's conditional statement.
func (f *FakeRepository) UpdateAfterSuccessfulLogin(_ context.Context, id person.ID, now, ownLock time.Time) (person.LockoutClear, error) {
	p, ok := f.rows[id]
	if !ok {
		return person.LockoutClear{}, person.ErrNotFound
	}
	if p.IsLocked(now) && !p.LockedUntil().Equal(ownLock) {
		return person.LockoutClear{LockedUntil: p.LockedUntil()}, nil
	}
	p.RegisterSuccessfulLogin(now)
	return person.LockoutClear{Cleared: true}, nil
}

// GetByIDForShare is [FakeRepository.GetByID]: the fake has no row locks.
func (f *FakeRepository) GetByIDForShare(ctx context.Context, id person.ID) (*person.Person, error) {
	return f.GetByID(ctx, id)
}

// GetByID returns the Person or [person.ErrNotFound].
func (f *FakeRepository) GetByID(_ context.Context, id person.ID) (*person.Person, error) {

	p, ok := f.rows[id]
	if !ok {
		return nil, person.ErrNotFound
	}
	return p, nil
}

// GetByIDs hydrates the supplied IDs into a map keyed by ID. Missing
// IDs are silently absent — NOT an error, per the interface contract
// (race-with-delete is possible). An empty input
// slice returns an empty (non-nil) map.
func (f *FakeRepository) GetByIDs(_ context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {

	out := make(map[person.ID]*person.Person, len(ids))
	for _, id := range ids {
		if p, ok := f.rows[id]; ok {
			out[id] = p
		}
	}
	return out, nil
}

// GetByEmail returns the Person by globally-unique email or
// [person.ErrNotFound].
func (f *FakeRepository) GetByEmail(_ context.Context, e email.Address) (*person.Person, error) {

	id, ok := f.emails[e.String()]
	if !ok {
		return nil, person.ErrNotFound
	}
	p, ok := f.rows[id]
	if !ok {
		return nil, person.ErrNotFound
	}
	return p, nil
}

// GetManyByEmail returns the Persons holding any of the emails; an email nobody holds is absent.
// The fake has no row locks.
func (f *FakeRepository) GetManyByEmail(_ context.Context, es []email.Address) ([]*person.Person, error) {
	out := make([]*person.Person, 0, len(es))
	seen := make(map[person.ID]struct{}, len(es))
	for _, e := range es {
		id, ok := f.emails[e.String()]
		if !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		if p, ok := f.rows[id]; ok {
			seen[id] = struct{}{}
			out = append(out, p)
		}
	}
	return out, nil
}
