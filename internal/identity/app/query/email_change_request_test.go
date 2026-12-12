package query_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
)

func TestGetEmailChangeRequest_NotFoundIsTyped(t *testing.T) {
	t.Parallel()
	h := query.NewGetEmailChangeRequestHandler(emailchangetest.NewFakeRepository())
	_, err := h.Handle(t.Context(), query.GetEmailChangeRequestQuery{TenantID: testTenantID, RequestID: "00000000-0000-0000-0000-000000000001"})
	if !isNotFound(err) {
		t.Fatalf("got %v, want emailchange.ErrNotFound", err)
	}
}

func TestListMyEmailChangeRequests_RequiresTenantAndRequester(t *testing.T) {
	t.Parallel()
	h := query.NewListMyEmailChangeRequestsHandler(emailchangetest.NewFakeRepository())
	if _, err := h.Handle(t.Context(), query.ListMyEmailChangeRequestsQuery{}); err == nil {
		t.Fatal("want an error")
	}
}

func TestListStaffEmailChangeRequests_RefusesAnUnknownApprover(t *testing.T) {
	t.Parallel()
	h := query.NewListStaffEmailChangeRequestsHandler(emailchangetest.NewFakeRepository())
	if _, err := h.Handle(t.Context(), query.ListStaffEmailChangeRequestsQuery{Approver: "nobody"}); err == nil {
		t.Fatal("want an error")
	}
}

func isNotFound(err error) bool { return errors.Is(err, emailchange.ErrNotFound) }
