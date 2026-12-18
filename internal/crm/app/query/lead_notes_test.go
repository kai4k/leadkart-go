package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote/leadnotetest"
)

// A lead's notes, newest first and paged, for any author, one who has left included; another lead's notes
// are not on the page.
func TestListLeadNotes_NewestFirstPagedAndKeepsLeavers(t *testing.T) {
	t.Parallel()
	repo := leadnotetest.NewFakeRepository()
	leaver := uuid.NewString()
	base := pinnedNow()
	add := func(lead, body string, at time.Time) {
		n, err := leadnote.New(leadnote.ID(ids.NewV7().String()), testTenantID, leadIDA, body, leaver, at)
		if lead != "" {
			n, err = leadnote.New(leadnote.ID(ids.NewV7().String()), testTenantID, crmlead.ID("01923400-0000-7000-8000-aaaaaaaa0011"), body, leaver, at)
		}
		if err != nil {
			t.Fatalf("seed: %v", err)
		}
		if _, err := repo.Add(t.Context(), n); err != nil {
			t.Fatalf("add: %v", err)
		}
	}
	add("", "first", base)
	add("", "second", base.Add(time.Hour))
	add("", "third", base.Add(2*time.Hour))
	add("other", "elsewhere", base.Add(3*time.Hour))

	h := query.NewListLeadNotesHandler(repo)
	p1, err := h.Handle(t.Context(), query.ListLeadNotesQuery{TenantID: testTenantID, LeadID: leadIDA, PageSize: 2})
	if err != nil || len(p1.Items) != 2 || !p1.HasMore || p1.Items[0].Body != "third" || p1.Items[1].Body != "second" || p1.Items[0].CreatedBy != leaver {
		t.Fatalf("page 1 = %+v, %v", p1, err)
	}
	cur, err := pagination.Decode(p1.NextCursor, pagination.BindTenant(pagination.ListCrmLeadNotes, testTenantID))
	if err != nil {
		t.Fatalf("cursor: %v", err)
	}
	p2, err := h.Handle(t.Context(), query.ListLeadNotesQuery{TenantID: testTenantID, LeadID: leadIDA, Cursor: cur, PageSize: 2})
	if err != nil || len(p2.Items) != 1 || p2.HasMore || p2.Items[0].Body != "first" {
		t.Fatalf("page 2 = %+v, %v", p2, err)
	}
}
