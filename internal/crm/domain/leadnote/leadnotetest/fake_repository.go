// Package leadnotetest is the in-memory [leadnote.Repository] for handler tests.
package leadnotetest

import (
	"context"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository keeps notes in memory. Single-test-owner: not safe for concurrent use.
type FakeRepository struct {
	Notes []*leadnote.LeadNote
	// Events counts the AddedEvents the adds raised (a replayed import row raises none).
	Events int
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository { return &FakeRepository{} }

var _ leadnote.Repository = (*FakeRepository)(nil)

// Add stores the note, or reports false for an import row already stored.
func (r *FakeRepository) Add(_ context.Context, n *leadnote.LeadNote) (bool, error) {
	if n.ImportID() != "" {
		for _, have := range r.Notes {
			if have.TenantID() == n.TenantID() && have.ImportID() == n.ImportID() && have.SourceKey() == n.SourceKey() {
				_ = n.PullEvents()
				return false, nil
			}
		}
	}
	r.Events += len(n.PullEvents())
	r.Notes = append(r.Notes, n)
	return true, nil
}

// ListPageByLead mirrors the adapter's keyset page: newest first on (created_at, id).
func (r *FakeRepository) ListPageByLead(_ context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*leadnote.LeadNote], error) {
	rows := r.ForLead(tenantID, leadID)
	slices.SortFunc(rows, func(a, b *leadnote.LeadNote) int {
		if c := b.CreatedAt().Compare(a.CreatedAt()); c != 0 {
			return c
		}
		return strings.Compare(b.ID().String(), a.ID().String())
	})
	if cursor != (pagination.Cursor{}) {
		rows = slices.DeleteFunc(rows, func(n *leadnote.LeadNote) bool {
			cmp := n.CreatedAt().Compare(cursor.SortValue)
			return cmp > 0 || (cmp == 0 && n.ID().String() >= cursor.ID)
		})
	}
	return pagination.BuildPage(rows, pagination.ClampPageSize(pageSize), pagination.BindTenant(pagination.ListCrmLeadNotes, tenantID), func(n *leadnote.LeadNote) pagination.Cursor {
		return pagination.Cursor{SortValue: n.CreatedAt(), ID: n.ID().String()}
	})
}

// ForLead is a test helper: the (tenant, lead)'s notes in unspecified order.
func (r *FakeRepository) ForLead(tenantID tenant.ID, leadID crmlead.ID) []*leadnote.LeadNote {
	out := []*leadnote.LeadNote{}
	for _, n := range r.Notes {
		if n.TenantID() == tenantID && n.LeadID() == leadID {
			out = append(out, n)
		}
	}
	return out
}
