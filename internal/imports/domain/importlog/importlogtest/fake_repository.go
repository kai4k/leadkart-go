// Package importlogtest holds the in-memory fake of the import log's repository and chunk ledger
// (ADR 0062: per-aggregate fakes beside the aggregate).
package importlogtest

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// FakeRepository is an in-memory [importlog.Repository]; Chunks is its [importlog.ChunkLedger]. Entries are
// keyed by (tenant, id): another company's entry is not found, as under row-level security. Each
// test owns its fake (no shared state, no locks).
type FakeRepository struct {
	entries map[key]importlog.Entry
	chunks  map[string]bool
}

type key struct {
	tenant tenant.ID
	id     importlog.ID
}

var _ importlog.Repository = (*FakeRepository)(nil)

var _ importlog.ChunkLedger = (*FakeChunkLedger)(nil)

// FakeChunkLedger is the in-memory [importlog.ChunkLedger] beside a [FakeRepository]; it shares the
// repository's chunk set, so ChunkCount sees what it records.
type FakeChunkLedger struct {
	chunks map[string]bool
}

// Chunks returns the chunk ledger beside this fake.
func (f *FakeRepository) Chunks() *FakeChunkLedger {
	return &FakeChunkLedger{chunks: f.chunks}
}

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{entries: map[key]importlog.Entry{}, chunks: map[string]bool{}}
}

// Seed stores e as it is (a test fixture).
func (f *FakeRepository) Seed(e *importlog.Entry) {
	f.entries[key{e.TenantID(), e.ID()}] = *e
}

// ChunkCount returns how many chunks the ledger holds.
func (f *FakeRepository) ChunkCount() int {
	return len(f.chunks)
}

// Add satisfies [importlog.Repository].
func (f *FakeRepository) Add(_ context.Context, e *importlog.Entry) error {
	f.entries[key{e.TenantID(), e.ID()}] = *e
	return nil
}

// GetByID satisfies [importlog.Repository].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id importlog.ID) (*importlog.Entry, error) {
	e, ok := f.entries[key{tenantID, id}]
	if !ok {
		return nil, importlog.ErrNotFound
	}
	return &e, nil
}

// UpdateByID satisfies [importlog.Repository].
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenant.ID, id importlog.ID, mutator func(*importlog.Entry) (bool, error)) error {
	e, ok := f.entries[key{tenantID, id}]
	if !ok {
		return importlog.ErrNotFound
	}
	store, err := mutator(&e)
	if err != nil || !store {
		return err
	}
	f.entries[key{tenantID, id}] = e
	return nil
}

// ListByKind satisfies [importlog.Repository]: newest first by (started_at, id), after the cursor.
func (f *FakeRepository) ListByKind(_ context.Context, tenantID tenant.ID, kind string, after pagination.Cursor, limit int) ([]*importlog.Entry, error) {
	var out []*importlog.Entry
	for k, e := range f.entries {
		if k.tenant != tenantID || e.Kind() != kind {
			continue
		}
		if after.ID != "" && !before(e.StartedAt(), e.ID().String(), after) {
			continue
		}
		out = append(out, &e)
	}
	slices.SortFunc(out, func(a, b *importlog.Entry) int {
		if c := b.StartedAt().Compare(a.StartedAt()); c != 0 {
			return c
		}
		return strings.Compare(b.ID().String(), a.ID().String())
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// before reports (at, id) < cursor in the list's descending order.
func before(at time.Time, id string, cur pagination.Cursor) bool {
	if c := at.Compare(cur.SortValue); c != 0 {
		return c < 0
	}
	return id < cur.ID
}

// Add satisfies [importlog.ChunkLedger].
func (f *FakeChunkLedger) Add(_ context.Context, _ tenant.ID, _ importlog.ID, c importlog.Chunk) (bool, error) {
	if f.chunks[c.ID] {
		return false, nil
	}
	f.chunks[c.ID] = true
	return true, nil
}

// ExistsChunk satisfies [importlog.ChunkLedger].
func (f *FakeChunkLedger) ExistsChunk(_ context.Context, _ tenant.ID, chunkID string) (bool, error) {
	return f.chunks[chunkID], nil
}
