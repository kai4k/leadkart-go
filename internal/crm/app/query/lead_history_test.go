package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

type fakeLeadHistory struct{ asked crmlead.ID }

func (f *fakeLeadHistory) ForLead(_ context.Context, _ tenancy.ID, id crmlead.ID, _ pagination.Cursor, _ int) (pagination.Page[query.LeadHistoryEvent], error) {
	f.asked = id
	return pagination.Page[query.LeadHistoryEvent]{Items: []query.LeadHistoryEvent{{ID: "e1"}}}, nil
}

// The read is for one lead in one company; without either it never reaches the audit trail.
func TestListLeadHistory_AsksForTheOneLead(t *testing.T) {
	t.Parallel()
	reader := &fakeLeadHistory{}
	h := query.NewListLeadHistoryHandler(reader)
	if _, err := h.Handle(t.Context(), query.ListLeadHistoryQuery{LeadID: leadIDA}); err == nil || reader.asked != "" {
		t.Fatalf("a read with no company: err %v, asked %q", err, reader.asked)
	}
	page, err := h.Handle(t.Context(), query.ListLeadHistoryQuery{TenantID: testTenantID, LeadID: leadIDA})
	if err != nil || len(page.Items) != 1 || reader.asked != leadIDA {
		t.Fatalf("page = %+v, %v, asked %q", page, err, reader.asked)
	}
}
