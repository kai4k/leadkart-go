package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type mobileHolders struct {
	holders map[string]membership.ID
	asked   *[]string
}

func (m mobileHolders) ListCurrentByMobiles(_ context.Context, _ tenant.ID, mobiles []string) (map[string]membership.ID, error) {
	*m.asked = append(*m.asked, mobiles...)
	out := map[string]membership.ID{}
	for _, mobile := range mobiles {
		if id, ok := m.holders[mobile]; ok {
			out[mobile] = id
		}
	}
	return out, nil
}

// Lane OW: CRM asks which current member holds each owner mobile; only E.164 mobiles are asked (a
// key that is no mobile names nobody) and nothing is read for none.
func TestCurrentMembersByMobile(t *testing.T) {
	t.Parallel()
	var asked []string
	h := query.NewCurrentMembersByMobileHandler(mobileHolders{holders: map[string]membership.ID{"+919829012345": testMembershipID}, asked: &asked})
	got, err := h.Handle(t.Context(), query.CurrentMembersByMobileQuery{TenantID: testTenantID, Mobiles: []string{"+919829012345", "+919829054321", "not-a-mobile", ""}})
	if err != nil || len(got) != 1 || got["+919829012345"] != testMembershipID {
		t.Fatalf("holders = %v, %v", got, err)
	}
	if len(asked) != 2 {
		t.Fatalf("asked %v, want the two E.164 mobiles", asked)
	}
	asked = nil
	if got, err := h.Handle(t.Context(), query.CurrentMembersByMobileQuery{TenantID: testTenantID}); err != nil || len(got) != 0 || len(asked) != 0 {
		t.Fatalf("no mobiles: %v, %v, asked %v", got, err, asked)
	}
	if _, err := h.Handle(t.Context(), query.CurrentMembersByMobileQuery{Mobiles: []string{"+919829012345"}}); err == nil {
		t.Fatal("want an error without a tenant")
	}
}
