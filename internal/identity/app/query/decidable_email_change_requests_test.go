package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type noPending struct{}

func (noPending) ListPending(context.Context, tenant.ID, emailchange.Approver, int, pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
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

func TestNewDecidableEmailChangeRequestsHandler_RequiresTheClock(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("want a panic: a handler never defaults its clock")
		}
	}()
	query.NewDecidableEmailChangeRequestsHandler(noUoW{}, noPending{}, noAuthority{}, nil)
}
