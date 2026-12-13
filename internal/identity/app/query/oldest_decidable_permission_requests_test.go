package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type noUoW struct{}

func (noUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

type noOldest struct{}

func (noOldest) ListOldestPending(context.Context, tenant.ID, permissionrequest.PendingFilter, int, int) (permissionrequest.OldestPending, error) {
	return permissionrequest.OldestPending{}, errors.New("must not be read")
}

type noAuthority struct {
	query.ApproverAuthorityReadModel
}

func TestOldestDecidablePermissionRequests_RefusesWhatItCannotAnswer(t *testing.T) {
	t.Parallel()
	h := query.NewOldestDecidablePermissionRequestsHandler(noUoW{}, noOldest{}, noAuthority{}, time.Now)
	if _, err := h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{}); err == nil {
		t.Error("a zero tenant is refused")
	}
	if _, err := h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: testTenantID}); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("a zero actor has no authority: %v", err)
	}
}

func TestNewOldestDecidablePermissionRequestsHandler_RequiresTheClock(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("want a panic: a handler never defaults its clock")
		}
	}()
	query.NewOldestDecidablePermissionRequestsHandler(noUoW{}, noOldest{}, noAuthority{}, nil)
}
