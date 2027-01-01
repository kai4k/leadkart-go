//go:build integration

// arch-test:no-synctest — real Postgres transactions; rollback is the proof, which a virtual
//   clock cannot model.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var errRoleStoreDown = errors.New("role store down")

// failingRoleAdds is the real role repository whose Add fails.
type failingRoleAdds struct{ *adapters.RoleRepository }

func (failingRoleAdds) Add(context.Context, *role.Role) error { return errRoleStoreDown }

// A company is registered whole or not at all: a failure while its roles are seeded leaves no
// company and no owner behind, so the same request can simply be sent again.
func TestRegisterTenant_FailedRoleSeedLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	persons := adapters.NewPersonRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)

	suffix := ids.NewV7().String()[24:]
	addr, err := email.New("owner-" + suffix + "@atomic.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	sl, err := slug.New("atomic-" + suffix)
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	register := command.NewRegisterTenantHandler(
		tx, tenants, persons, adapters.NewMembershipRepository(pool, tx),
		failingRoleAdds{adapters.NewRoleRepository(pool, tx)},
		adapters.NewRefreshTokenFamilyRepository(pool, tx), adapters.NewLoginRepository(pool, tx), testNewStamp,
		func() time.Time { return time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC) },
		func() tenancy.ID { return tenancy.ID(ids.NewV7().String()) },
		func() person.ID { return person.ID(ids.NewV7().String()) },
		func() memberid.ID { return memberid.ID(ids.NewV7().String()) },
	).WithBreachChecker(passwordpolicy.Noop{})

	_, err = register.Handle(ctx, command.RegisterTenantCommand{
		Slug: sl, LegalName: "Atomic Pharma Pvt Ltd", DisplayName: "Atomic",
		AdminEmail: addr, AdminPassword: importOwnerPassword, AdminFirstName: "Atomic", AdminLastName: "Owner",
	})
	if !errors.Is(err, errRoleStoreDown) {
		t.Fatalf("err = %v, want the role store failure", err)
	}
	if _, err := tenants.GetBySlug(ctx, sl); !errors.Is(err, tenant.ErrNotFound) {
		t.Errorf("company after a failed registration: err = %v, want tenant.ErrNotFound", err)
	}
	if _, err := persons.GetByEmail(ctx, addr); !errors.Is(err, person.ErrNotFound) {
		t.Errorf("owner after a failed registration: err = %v, want person.ErrNotFound", err)
	}
}
