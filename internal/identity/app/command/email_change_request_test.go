package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

var errReadDown = errors.New("the database is down")

// failingMember is a membership store whose read of one member fails.
type failingMember struct {
	membership.Repository
	id memberid.ID
}

func (f failingMember) GetByID(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (*membership.Membership, error) {
	if id == f.id {
		return nil, errReadDown
	}
	return f.Repository.GetByID(ctx, tenantID, id)
}

func TestAuthorizeEmailChangeRequestView_ReadFailureIsNotNotFound(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	id, err := w.workflow().Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "one@example.com"), Reason: "my new address", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	broken := command.NewEmailChangeRequestHandlers(w.guard, fakeUoW{}, w.lock, failingMember{Repository: w.following(), id: exec.ID()}, w.roles, w.personsRepo(), w.logins,
		testNewStamp, w.families, w.requestsRepo(), awClock,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) }, func() person.ID { return person.ID(ids.NewV7().String()) })
	err = broken.Authorize.Handle(t.Context(), command.AuthorizeEmailChangeRequestViewCommand{TenantID: awTenant, RequestID: id, Actor: w.adminOf(t, admin)})
	if !errors.Is(err, errReadDown) {
		t.Fatalf("view: %v, want the read error", err)
	}
	err = broken.Decide.Handle(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: id, Approve: true, Actor: w.adminOf(t, admin)})
	if !errors.Is(err, errReadDown) {
		t.Fatalf("decide: %v, want the read error", err)
	}
}
