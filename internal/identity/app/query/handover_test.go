package query_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type fixedPlanner struct {
	plan membership.PlannedHandover
	err  error
}

func (f fixedPlanner) PlanFor(context.Context, tenant.ID, membership.ID, authority.Actor, membership.HandoverReach, membership.HandoverReach) (membership.PlannedHandover, error) {
	return f.plan, f.err
}

type fixedRequests struct {
	raised  []*permissionrequest.Request
	waiting int
}

func (f fixedRequests) GetPendingForMembership(context.Context, tenant.ID, membership.ID) ([]*permissionrequest.Request, error) {
	return f.raised, nil
}
func (f fixedRequests) ListOldestPending(context.Context, tenant.ID, permissionrequest.PendingFilter, int, int) (permissionrequest.OldestPending, error) {
	return permissionrequest.OldestPending{Waiting: f.waiting}, nil
}

func TestHandoverPreview_CountsWhatWaitsOnTheLeaver(t *testing.T) {
	t.Parallel()
	h := query.NewHandoverPreviewHandler(fixedPlanner{}, fixedRequests{waiting: 4})
	got, err := h.Handle(t.Context(), query.HandoverPreviewQuery{TenantID: testTenantID, MembershipID: testMembershipID})
	if err != nil || got.RequestsWaitingOnThem != 4 || got.PendingRequestsRaised != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestHandoverPreview_RefusesWhatTheDeactivationRefuses(t *testing.T) {
	t.Parallel()
	boom := errors.New("not yours to deactivate")
	h := query.NewHandoverPreviewHandler(fixedPlanner{err: boom}, fixedRequests{})
	if _, err := h.Handle(t.Context(), query.HandoverPreviewQuery{TenantID: testTenantID, MembershipID: testMembershipID}); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if _, err := h.Handle(t.Context(), query.HandoverPreviewQuery{}); err == nil {
		t.Fatal("a zero query is refused")
	}
}
