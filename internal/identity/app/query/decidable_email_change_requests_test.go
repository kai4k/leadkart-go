package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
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

// twoPages is a queue whose oldest page is not the caller's to decide.
type twoPages struct{}

func (twoPages) ListPending(_ context.Context, tid tenancy.ID, _ emailchange.Approver, _ int, c pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	page := func(requester memberid.ID) []*emailchange.Request {
		return []*emailchange.Request{emailchange.UnmarshalFromDB(emailchange.Snapshot{Requester: requester})}
	}
	if c.ID == "" {
		next, err := pagination.Encode(pagination.Cursor{SortValue: time.Unix(1, 0), ID: string(testMembershipID)}, pagination.BindTenant(pagination.ListIdentityEmailChangeRequests, tid))
		return pagination.Page[*emailchange.Request]{Items: page(testMembershipID), HasMore: true, NextCursor: next}, err
	}
	return pagination.Page[*emailchange.Request]{Items: page(callerMembershipID)}, nil
}

type managesOnly struct {
	query.ApproverAuthorityReadModel
	id memberid.ID
}

func (managesOnly) FreshActor(_ context.Context, _ tenancy.ID, token authority.Actor, _ time.Time) (authority.Actor, error) {
	return token, nil
}

func (m managesOnly) ManageableRequesters(_ context.Context, _ tenancy.ID, _ authority.Actor, _ []memberid.ID, _ time.Time) (map[memberid.ID]bool, error) {
	return map[memberid.ID]bool{m.id: true}, nil
}

func TestDecidableEmailChangeRequests_NeverAnswersAnEmptyPageWhileMoreRemain(t *testing.T) {
	t.Parallel()
	h := query.NewDecidableEmailChangeRequestsHandler(noUoW{}, twoPages{}, managesOnly{id: callerMembershipID}, time.Now)
	got, err := h.Handle(t.Context(), query.DecidableEmailChangeRequestsQuery{TenantID: testTenantID, Actor: actorOfRank(t, callerMembershipID, 0, true)})
	if err != nil || len(got.Items) != 1 || got.HasMore {
		t.Fatalf("got %+v, %v", got, err)
	}
}
