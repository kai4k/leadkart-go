package query_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
)

func TestListStaffEmailChangeRequests_RefusesAnUnknownApprover(t *testing.T) {
	t.Parallel()
	h := query.NewListStaffEmailChangeRequestsHandler(emailchangetest.NewFakeRepository())
	if _, err := h.Handle(t.Context(), query.ListStaffEmailChangeRequestsQuery{Approver: "nobody"}); err == nil {
		t.Fatal("want an error")
	}
}
