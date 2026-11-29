package command_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// breachedWord is a checker that reports exactly one password as breached.
type breachedWord string

func (b breachedWord) IsBreached(_ context.Context, plaintext string) (bool, error) {
	return plaintext == string(b), nil
}

// The breached and common password block (NIST SP 800-63B §5.1.1.2) runs at EVERY
// password set, the administrator-chosen temporary passwords included: they are
// sprayable until changed (the compensating control of the per-person sign-in limit,
// ADR 0068 D11 addendum 2). A refused password writes nothing.
func TestCreateUser_RefusesABreachedTemporaryPassword(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("recruit@example.test")
	persons := seedPersonRepo(t, nil)
	h := newCreateUserHandlerT(fakeUoW{}, persons, newFakeMembershipRepo(), defaultTenantRepo(t), policyNow, testNewPersonID, testNewMembershipID).
		WithBreachChecker(breachedWord("Pharma@123"))
	_, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenant.ID("11111111-1111-1111-1111-111111111111"), Email: addr, Password: "Pharma@123", FirstName: "R", LastName: "T",
	})
	if !errors.Is(err, command.ErrPasswordBreached) {
		t.Fatalf("err = %v, want ErrPasswordBreached", err)
	}
	if _, err := persons.GetByEmail(t.Context(), addr); !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("a refused create added the person: %v", err)
	}
}

func TestRegisterTenant_RefusesABreachedAdminPassword(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	h := b2NewRegisterHandler(deps).WithBreachChecker(breachedWord("Welcome@123"))
	cmd := b2RegisterCmd(t)
	cmd.AdminPassword = "Welcome@123"
	if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, command.ErrPasswordBreached) {
		t.Fatalf("err = %v, want ErrPasswordBreached", err)
	}
	if all := deps.tenants.(*tenanttest.FakeRepository).All(); len(all) != 0 {
		t.Fatalf("a refused registration added a tenant: %d", len(all))
	}
}

// Fail closed: a handler with no checker wired refuses to set any password rather than
// set one unchecked.
func TestPasswordSets_WithoutABreachCheckerRefuse(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("recruit@example.test")
	create := command.NewCreateUserHandler(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), policyNow, testNewPersonID, testNewMembershipID).
		WithAuthority(&fakeAuthorityLock{}, roletest.NewFakeRepository())
	_, err := create.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenant.ID("11111111-1111-1111-1111-111111111111"), Email: addr, Password: "Tr0ub4dor&3-fresh-passphrase", FirstName: "R", LastName: "T",
	})
	if err == nil || !strings.Contains(err.Error(), "breach checker") {
		t.Fatalf("create user without a breach checker: %v, want a wiring refusal", err)
	}
	d := b2NewRegisterDeps()
	register := command.NewRegisterTenantHandler(d.uow, d.tenants, d.persons, d.memberships, d.roles, policyNow,
		func() tenant.ID { return tenant.ID(ids.NewV7().String()) },
		func() person.ID { return person.ID(ids.NewV7().String()) },
		func() membership.ID { return membership.ID(ids.NewV7().String()) })
	if _, err := register.Handle(t.Context(), b2RegisterCmd(t)); err == nil || !strings.Contains(err.Error(), "breach checker") {
		t.Fatalf("register tenant without a breach checker: %v, want a wiring refusal", err)
	}
}
