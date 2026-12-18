// Package calllogtest provides the in-memory FakeRepository implementing
// [calllog.Repository]. Used by app-layer handler tests + downstream
// integration scenarios that need a working CallLog store without a
// Postgres dependency.
//
// TDL CANON (ThreeDotsLabs Wild Workouts + "Go with the Domain"):
//
//   - The fake lives in a sibling package <aggregate>test/, co-located
//     with the domain aggregate it implements an interface from. Same
//     visibility surface as the aggregate itself; no special test-side
//     plumbing.
//   - The fake is a FAITHFUL implementation of [calllog.Repository] —
//     not a mock-with-canned-responses. It honors every contract
//     guarantee: append-only Add (no UpdateByID surface), ErrNotFound
//     on missing GetByID, per-lead ListByLead filter, tenant-scoped
//     reads return ErrNotFound for cross-tenant rows (mirrors the
//     SQL adapter's RLS-bound behavior).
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
package calllogtest

import (
	"context"
	"github.com/google/uuid"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository is the in-memory implementation of
// [calllog.Repository]. Zero-value-NOT-usable — construct via
// [NewFakeRepository] so the internal map is initialised.
// Single-test-owner: do NOT share one instance across tests; each test
// creates its own.
type FakeRepository struct {
	// ByID is the live call-log index. CallLogs are append-only — no
	// soft-delete surface at slice 1.
	ByID map[calllog.ID]*calllog.CallLog
}

// NewFakeRepository returns an empty in-memory CallLog repository.
// Single-test-owner — each test should construct its own instance;
// do NOT share one fake across parallel tests (no internal sync).
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{ByID: map[calllog.ID]*calllog.CallLog{}}
}

// Compile-time interface conformance gate. Drift in
// [calllog.Repository] (a method renamed, signature changed) breaks
// at build time before any test runs.
var _ calllog.Repository = (*FakeRepository)(nil)

// Add appends a new call-log row. Drains the aggregate's events via
// PullEvents to mirror the adapter's outbox-drain on commit (the fake
// discards them — assertions on the wire shape belong in
// integrationevents arch tests).
func (r *FakeRepository) Add(_ context.Context, c *calllog.CallLog) error {

	r.ByID[c.ID()] = c
	_ = c.PullEvents() // discard for fake
	return nil
}

// GetByID returns the call log from the supplied tenant or
// [calllog.ErrNotFound]. Cross-tenant rows return ErrNotFound to
// mirror the SQL adapter's RLS-bound behavior.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id calllog.ID) (*calllog.CallLog, error) {

	c, ok := r.ByID[id]
	if !ok {
		return nil, calllog.ErrNotFound
	}
	if c.TenantID() != tenantID {
		return nil, calllog.ErrNotFound
	}
	return c, nil
}

// ListPageByLead mirrors the adapter's keyset page: newest first on (logged_at, id).
func (r *FakeRepository) ListPageByLead(_ context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*calllog.CallLog], error) {
	rows := r.ForLead(tenantID, leadID)
	slices.SortFunc(rows, func(a, b *calllog.CallLog) int {
		if c := b.LoggedAt().Compare(a.LoggedAt()); c != 0 {
			return c
		}
		return strings.Compare(b.ID().String(), a.ID().String())
	})
	if cursor != (pagination.Cursor{}) {
		rows = slices.DeleteFunc(rows, func(c *calllog.CallLog) bool {
			cmp := c.LoggedAt().Compare(cursor.SortValue)
			return cmp > 0 || (cmp == 0 && c.ID().String() >= cursor.ID)
		})
	}
	return pagination.BuildPage(rows, pagination.ClampPageSize(pageSize), pagination.BindTenant(pagination.ListCrmCallLogs, tenantID), func(c *calllog.CallLog) pagination.Cursor {
		return pagination.Cursor{SortValue: c.LoggedAt(), ID: c.ID().String()}
	})
}

// ForLead is a test helper, not part of [calllog.Repository]: every call log of the (tenant, leadID)
// in unspecified order. Cross-tenant rows are filtered out to mirror the SQL adapter's RLS-bound
// behavior. The newest-first keyset order is [FakeRepository.ListPageByLead] and the adapter's.
func (r *FakeRepository) ForLead(tenantID tenant.ID, leadID crmlead.ID) []*calllog.CallLog {
	out := []*calllog.CallLog{}
	for _, c := range r.ByID {
		if c.TenantID() != tenantID {
			continue
		}
		if c.LeadID() == leadID {
			out = append(out, c)
		}
	}
	return out
}

// AddMany stores the calls of one import chunk; a source key already held is [calllog.ErrSourceKeyTaken].
func (r *FakeRepository) AddMany(_ context.Context, _ tenant.ID, calls []*calllog.CallLog) error {
	for _, c := range calls {
		for _, have := range r.ByID {
			if c.SourceKey() != "" && have.TenantID() == c.TenantID() && have.SourceKey() == c.SourceKey() {
				return calllog.ErrSourceKeyTaken
			}
		}
	}
	for _, c := range calls {
		_ = c.PullEvents()
		r.ByID[c.ID()] = c
	}
	return nil
}

// ListIDsBySourceKeys is the calls of tenantID carrying one of keys.
func (r *FakeRepository) ListIDsBySourceKeys(_ context.Context, tenantID tenant.ID, keys []string) (map[string]calllog.Keyed, error) {
	out := map[string]calllog.Keyed{}
	for _, c := range r.ByID {
		if c.TenantID() == tenantID && c.SourceKey() != "" && slices.Contains(keys, c.SourceKey()) {
			id, _ := uuid.Parse(c.ImportID())
			out[c.SourceKey()] = calllog.Keyed{ID: c.ID(), ImportID: id}
		}
	}
	return out, nil
}
