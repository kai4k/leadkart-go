//go:build integration

// arch-test:no-timeout-needed — the per-test clone database; pgxpool timeouts and
//   the package-level test timeout bound execution.
//
// SQL-CONTRACT COVERAGE (ADR 0062): UpdateByID of an email-change request locks the row before its
// updateFn reads it, so an approve racing a withdrawal decides the request exactly once.

package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
)

func TestEmailChangeRequestRepository_UpdateByID_ApproveAndWithdrawDecideOnce(t *testing.T) {
	t.Parallel()
	w := newECRWorld(t)
	tn := seedTenant(t, w.tenants)
	p, requester := w.member(t, tn.ID(), faketest.New(t).Email("ecr-race"))
	_, admin := w.member(t, tn.ID(), faketest.New(t).Email("ecr-race-admin"))
	r := w.file(t, tn.ID(), requester, p, faketest.New(t).Email("ecr-race-new"), emailchange.ApproverCompany, testNow)

	requireSecondWriterQueues(t, "GetEmailChangeRequestByIDForUpdate",
		func(ctx context.Context, locked func()) error {
			return w.requests.UpdateByID(ctx, tn.ID(), r.ID(), func(x *emailchange.Request) (bool, error) {
				locked()
				return true, x.Approve(emailchange.Decider{Membership: admin}, testNow)
			})
		},
		func(read func()) error {
			err := w.requests.UpdateByID(t.Context(), tn.ID(), r.ID(), func(x *emailchange.Request) (bool, error) {
				read()
				return true, x.Cancel(emailchange.CancelWithdrawn, requester, testNow)
			})
			if errors.Is(err, emailchange.ErrNotPending) {
				return nil
			}
			return errors.Join(errors.New("the withdrawal must find the request already decided"), err)
		})

	got, err := w.requests.GetByID(t.Context(), tn.ID(), r.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got.State() != emailchange.StateApproved {
		t.Fatalf("state %s, want approved", got.State())
	}
}
