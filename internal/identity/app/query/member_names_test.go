package query_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// namesReader is a MemberNameReader over a fixed company; it answers only ids of testTenantID, in
// no particular order, like the SQL it stands for.
type namesReader struct {
	names  map[membership.ID]query.MemberName
	asked  []membership.ID
	tenant tenant.ID
}

func (r *namesReader) NamesOf(_ context.Context, tenantID tenant.ID, ids []membership.ID) ([]query.MemberName, error) {
	r.asked, r.tenant = ids, tenantID
	var out []query.MemberName
	for i := len(ids) - 1; i >= 0; i-- { // reversed: the handler restores the asked order
		if n, ok := r.names[ids[i]]; ok && tenantID == testTenantID {
			out = append(out, n)
		}
	}
	return out, nil
}

func newNamesHandler() (query.ResolveMemberNamesHandler, *namesReader) {
	r := &namesReader{names: map[membership.ID]query.MemberName{
		"aaaaaaaa-0000-0000-0000-000000000001": {ID: "aaaaaaaa-0000-0000-0000-000000000001", DisplayName: "Asha Rao", Status: "active"},
		"aaaaaaaa-0000-0000-0000-000000000002": {ID: "aaaaaaaa-0000-0000-0000-000000000002", DisplayName: "Vikram Leaver", Status: "left"},
	}}
	return query.NewResolveMemberNamesHandler(r), r
}

// ADR 0076 V11: a name resolves for good, an inactive member included, in the order asked, and
// an unknown or foreign id is simply absent (never an error that says it exists elsewhere).
func TestResolveMemberNames_InOrderAskedWithInactiveMembersAndWithoutUnknownOnes(t *testing.T) {
	t.Parallel()
	h, r := newNamesHandler()
	got, err := h.Handle(t.Context(), query.ResolveMemberNamesQuery{TenantID: testTenantID, IDs: []membership.ID{
		"aaaaaaaa-0000-0000-0000-000000000002", "99999999-9999-9999-9999-999999999999", "aaaaaaaa-0000-0000-0000-000000000001", "aaaaaaaa-0000-0000-0000-000000000002"}})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(got) != 2 || got[0].DisplayName != "Vikram Leaver" || got[0].Status != "left" || got[1].DisplayName != "Asha Rao" || got[1].Status != "active" {
		t.Fatalf("got %+v, want the leaver then Asha, once each", got)
	}
	if len(r.asked) != 3 || r.tenant != testTenantID {
		t.Errorf("the reader was asked %v for %s, want the 3 distinct ids for the tenant", r.asked, r.tenant)
	}
	other, err := h.Handle(t.Context(), query.ResolveMemberNamesQuery{TenantID: otherTenantID, IDs: []membership.ID{"aaaaaaaa-0000-0000-0000-000000000001"}})
	if err != nil || len(other) != 0 {
		t.Errorf("another company: %+v, %v, want nobody", other, err)
	}
}

func TestResolveMemberNames_Bounds(t *testing.T) {
	t.Parallel()
	h, _ := newNamesHandler()
	if _, err := h.Handle(t.Context(), query.ResolveMemberNamesQuery{TenantID: testTenantID}); !errors.Is(err, query.ErrNoMemberIDs) {
		t.Errorf("no ids: err = %v, want ErrNoMemberIDs", err)
	}
	many := make([]membership.ID, query.MaxMemberNames+1)
	for i := range many {
		many[i] = membership.ID(fmt.Sprintf("33333333-0000-0000-0000-%012d", i))
	}
	if _, err := h.Handle(t.Context(), query.ResolveMemberNamesQuery{TenantID: testTenantID, IDs: many}); !errors.Is(err, query.ErrTooManyMemberIDs) {
		t.Errorf("%d ids: err = %v, want ErrTooManyMemberIDs", len(many), err)
	}
	if _, err := h.Handle(t.Context(), query.ResolveMemberNamesQuery{TenantID: testTenantID, IDs: many[:query.MaxMemberNames]}); err != nil {
		t.Errorf("exactly %d ids: %v", query.MaxMemberNames, err)
	}
	if _, err := h.Handle(t.Context(), query.ResolveMemberNamesQuery{IDs: many[:1]}); err == nil {
		t.Error("zero tenant accepted")
	}
}

const otherTenantID = tenant.ID("55555555-5555-5555-5555-555555555555")
