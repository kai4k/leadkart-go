package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
)

type noPending struct{}

func (noPending) ListPending(context.Context, tenancy.ID, emailchange.Approver, int, pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	return pagination.Page[*emailchange.Request]{}, errors.New("must not be read")
}

func TestDecidableEmailChangeRequests_ACallerWhoMayManageNoSignInReadsNothing(t *testing.T) {
	t.Parallel()
	h := query.NewDecidableEmailChangeRequestsHandler(noUoW{}, noPending{}, noAuthority{}, time.Now)
	got, err := h.Handle(t.Context(), query.DecidableEmailChangeRequestsQuery{TenantID: testTenantID})
	if err != nil || len(got.Items) != 0 || got.HasMore {
		t.Fatalf("got %+v, %v", got, err)
	}
}
