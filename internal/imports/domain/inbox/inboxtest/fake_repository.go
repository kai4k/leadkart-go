// Package inboxtest holds the in-memory fake of the Import inbox's repository (ADR 0062: per-aggregate
// fakes beside the aggregate).
package inboxtest

import (
	"bytes"
	"context"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// FakeRepository is an in-memory [inbox.Repository]. Rows are keyed by (tenant, id): another
// company's row is not found, as under row-level security. Each test owns its fake (no shared state,
// no locks). Stored rows are snapshots, so a caller's row is never the stored one.
type FakeRepository struct {
	rows map[key]inbox.RowSnapshot
}

type key struct {
	tenant tenancy.ID
	id     inbox.ID
}

var _ inbox.Repository = (*FakeRepository)(nil)

// NewFakeRepository returns an empty fake.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{rows: map[key]inbox.RowSnapshot{}}
}

// Len returns how many rows the fake holds, every company and status.
func (f *FakeRepository) Len() int { return len(f.rows) }

// AddMany satisfies [inbox.Repository]: a row with an open twin is not written (the adapter's ON
// CONFLICT DO NOTHING on the open-twin index; the one spec is import_inbox.sql InsertInboxRows), every other
// row is added, stored as its snapshot (a new row's version 0).
func (f *FakeRepository) AddMany(_ context.Context, rows ...*inbox.Row) (int, error) {
	added := 0
	for _, r := range rows {
		s := r.Snapshot()
		if _, ok := f.rows[key{s.TenantID, s.ID}]; ok { // ON CONFLICT DO NOTHING on the id as well
			continue
		}
		if s.Status == inbox.StatusOpen {
			if _, ok := f.openTwin(s); ok {
				continue
			}
		}
		f.rows[key{s.TenantID, s.ID}] = s
		added++
	}
	return added, nil
}

// ListOpenTwins satisfies [inbox.Repository].
func (f *FakeRepository) ListOpenTwins(_ context.Context, tenantID tenancy.ID, rows []*inbox.Row) ([]*inbox.Row, error) {
	return f.match(tenantID, func(s inbox.RowSnapshot) bool {
		return s.Status == inbox.StatusOpen && slices.ContainsFunc(rows, func(r *inbox.Row) bool {
			return r.Kind() == s.Kind && r.SourceKey() == s.SourceKey && bytes.Equal(r.Fingerprint(), s.Fingerprint)
		})
	}), nil
}

// openTwin answers the key of s's open twin (same company, kind, key and fingerprint), if any.
func (f *FakeRepository) openTwin(s inbox.RowSnapshot) (key, bool) {
	for k, o := range f.rows {
		if o.TenantID == s.TenantID && o.Status == inbox.StatusOpen && o.Kind == s.Kind &&
			o.SourceKey == s.SourceKey && bytes.Equal(o.Fingerprint, s.Fingerprint) {
			return k, true
		}
	}
	return key{}, false
}

// GetByID satisfies [inbox.Repository].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id inbox.ID) (*inbox.Row, error) {
	s, ok := f.rows[key{tenantID, id}]
	if !ok {
		return nil, inbox.ErrNotFound
	}
	return inbox.UnmarshalFromDB(s), nil
}

// UpdateByID satisfies [inbox.Repository].
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenancy.ID, id inbox.ID, fn func(*inbox.Row) (bool, error)) error {
	s, ok := f.rows[key{tenantID, id}]
	if !ok {
		return inbox.ErrNotFound
	}
	r := inbox.UnmarshalFromDB(s)
	commit, err := fn(r)
	if err != nil {
		return err
	}
	if !commit {
		return nil
	}
	if next := r.Snapshot(); next.Status == inbox.StatusOpen {
		if k, ok := f.openTwin(next); ok && k.id != next.ID {
			return &inbox.OpenTwinError{TwinID: k.id} // the open-twin unique index
		}
	}
	f.store(s, r)
	return nil
}

// UpdateByIDs satisfies [inbox.Repository]: every row is applied, or none (the first error).
func (f *FakeRepository) UpdateByIDs(_ context.Context, tenantID tenancy.ID, ids []inbox.ID, fn func(*inbox.Row) (bool, error)) error {
	rows := f.match(tenantID, func(s inbox.RowSnapshot) bool { return slices.Contains(ids, s.ID) })
	return f.applyAll(rows, fn)
}

// applyAll runs fn on each row and stores the changed ones once every fn answered.
func (f *FakeRepository) applyAll(rows []*inbox.Row, fn func(*inbox.Row) (bool, error)) error {
	type change struct {
		was inbox.RowSnapshot
		row *inbox.Row
	}
	var changes []change
	for _, r := range rows {
		was := r.Snapshot()
		commit, err := fn(r)
		if err != nil {
			return err
		}
		if commit {
			changes = append(changes, change{was, r})
		}
	}
	for _, c := range changes {
		f.store(c.was, c.row)
	}
	return nil
}

// store keeps r as the next version of the row stored as was.
func (f *FakeRepository) store(was inbox.RowSnapshot, r *inbox.Row) {
	next := r.Snapshot()
	next.Version = was.Version + 1
	f.rows[key{was.TenantID, was.ID}] = next
}

// UpdateOpenByKeys satisfies [inbox.Repository]: every row is applied, or none (the first error).
func (f *FakeRepository) UpdateOpenByKeys(ctx context.Context, tenantID tenancy.ID, kind string, keys []string, fn func(*inbox.Row) (bool, error)) error {
	rows, _ := f.ListOpenByKeys(ctx, tenantID, kind, keys)
	return f.applyAll(rows, fn)
}

// ListOpenByKeys satisfies [inbox.Repository].
func (f *FakeRepository) ListOpenByKeys(_ context.Context, tenantID tenancy.ID, kind string, keys []string) ([]*inbox.Row, error) {
	return f.match(tenantID, func(s inbox.RowSnapshot) bool {
		return s.Status == inbox.StatusOpen && s.Kind == kind && slices.Contains(keys, s.SourceKey)
	}), nil
}

// ListOpenWaitingOn satisfies [inbox.Repository]: oldest first.
func (f *FakeRepository) ListOpenWaitingOn(_ context.Context, tenantID tenancy.ID, kind string, keys []string) ([]*inbox.Row, error) {
	out := f.match(tenantID, func(s inbox.RowSnapshot) bool {
		return s.Status == inbox.StatusOpen && s.WaitingFor != nil && s.WaitingFor.Kind == kind && slices.Contains(keys, s.WaitingFor.SourceKey)
	})
	slices.Reverse(out)
	return out, nil
}

// ListWaitingOn satisfies [inbox.Repository]: oldest first, at most limit.
func (f *FakeRepository) ListWaitingOn(_ context.Context, tenantID tenancy.ID, parent inbox.Ref, kinds []string, limit int) ([]*inbox.Row, error) {
	out := f.waitingOn(tenantID, parent, kinds)
	slices.Reverse(out)
	return out[:min(limit, len(out))], nil
}

// CountWaitingOn satisfies [inbox.Repository].
func (f *FakeRepository) CountWaitingOn(_ context.Context, tenantID tenancy.ID, parent inbox.Ref, kinds []string) (int, error) {
	return len(f.waitingOn(tenantID, parent, kinds)), nil
}

func (f *FakeRepository) waitingOn(tenantID tenancy.ID, parent inbox.Ref, kinds []string) []*inbox.Row {
	return f.match(tenantID, func(s inbox.RowSnapshot) bool {
		return s.WaitingFor != nil && *s.WaitingFor == parent && slices.Contains(kinds, s.Kind)
	})
}

// ListByFilter satisfies [inbox.Repository]: newest first by (created_at, id), after the cursor.
func (f *FakeRepository) ListByFilter(_ context.Context, tenantID tenancy.ID, filter inbox.Filter, after pagination.Cursor, limit int) ([]*inbox.Row, error) {
	out := f.match(tenantID, func(s inbox.RowSnapshot) bool {
		switch {
		case len(filter.Kinds) > 0 && !slices.Contains(filter.Kinds, s.Kind):
			return false
		case filter.ImportID != "" && s.ImportID != filter.ImportID && s.LastImportID != filter.ImportID:
			return false
		case filter.Status != "" && s.Status != filter.Status:
			return false
		case after.ID == "":
			return true
		}
		if c := s.CreatedAt.Compare(after.SortValue); c != 0 {
			return c < 0
		}
		return s.ID.String() < after.ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// match answers the tenant's rows that keep holds for, newest first by (created_at, id).
func (f *FakeRepository) match(tenantID tenancy.ID, keep func(inbox.RowSnapshot) bool) []*inbox.Row {
	var out []*inbox.Row
	for k, s := range f.rows {
		if k.tenant == tenantID && keep(s) {
			out = append(out, inbox.UnmarshalFromDB(s))
		}
	}
	slices.SortFunc(out, func(a, b *inbox.Row) int {
		if c := b.CreatedAt().Compare(a.CreatedAt()); c != 0 {
			return c
		}
		return strings.Compare(b.ID().String(), a.ID().String())
	})
	return out
}
