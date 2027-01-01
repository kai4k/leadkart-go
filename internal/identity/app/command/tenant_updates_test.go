package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/postaladdress"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// membershipsWithSuperAdmin overrides the shared fake's
// ExistsActiveSuperAdmin (which always conservatively returns false) so
// tenant-lifecycle tests can exercise the platform-tenant-deletion
// guard from [tenant_lifecycle.go ensureNotPlatformTenant]. `hasErr`
// triggers the generic-error wrap path; `hasFlag` triggers the
// ErrPlatformTenantUndeletable arm.
type membershipsWithSuperAdmin struct {
	*membershiptest.FakeRepository
	hasFlag bool
	hasErr  error
}

func (m *membershipsWithSuperAdmin) ExistsActiveSuperAdmin(_ context.Context, _ tenancy.ID) (bool, error) {
	if m.hasErr != nil {
		return false, m.hasErr
	}
	return m.hasFlag, nil
}

// platformTenantMembers returns a membership repo that reports
// ExistsActiveSuperAdmin=true — i.e. the supplied tenant holds a
// SuperAdmin role-holder + is therefore the platform tenant.
func platformTenantMembers() *membershipsWithSuperAdmin {
	return &membershipsWithSuperAdmin{
		FakeRepository: membershiptest.NewFakeRepository(),
		hasFlag:        true,
	}
}

// boomingPlatformGuard returns a membership repo whose
// ExistsActiveSuperAdmin call fails. Exercises the wrapped
// `"platform-tenant guard: %w"` branch.
func boomingPlatformGuard(err error) *membershipsWithSuperAdmin {
	return &membershipsWithSuperAdmin{
		FakeRepository: membershiptest.NewFakeRepository(),
		hasErr:         err,
	}
}

// _ = memberid.ID compile-time guard.
var _ = memberid.ID("")

// The tenant-side fake lives in internal/identity/domain/tenant/tenanttest/
// per TDL Wild Workouts canon — co-located with the aggregate it
// fakes. newFakeTenantRepo is preserved as a one-line alias so existing
// tests don't need rewriting.
func newFakeTenantRepo() *tenanttest.FakeRepository { return tenanttest.NewFakeRepository() }

func newTenant(t *testing.T) *tenant.Tenant {
	t.Helper()

	tenantSlug, err := slug.New("acme-pharma")
	if err != nil {
		t.Fatalf("slug.New: %v", err)
	}
	addr, _ := email.New("admin@acme.test")
	tn, err := tenant.New(
		tenancy.ID("11111111-1111-1111-1111-111111111111"),
		tenantSlug, "Acme Pharma Pvt Ltd", "Acme Pharma", addr,
		testNow,
	)
	if err != nil {
		t.Fatalf("tenant.Register: %v", err)
	}
	tn.PullEvents() // discard registration event for cleaner per-test assertions
	return tn
}

// ----- Lifecycle handlers: input + guard + state-machine coverage --------
//
// Table-driven for the trivial input-validation arms; named tests for
// the higher-signal guard / aggregate-rejection / propagation branches.

// TestSuspendTenant_PlatformTenant_RejectsBeforeTransition exercises
// the platform-tenant guard arm: if the tenant holds an active SuperAdmin
// role-holder, Suspend short-circuits with ErrPlatformTenantUndeletable
// BEFORE any aggregate transition fires.
func TestSuspendTenant_PlatformTenant_RejectsBeforeTransition(t *testing.T) {
	t.Parallel()
	repo := newFakeTenantRepo()
	tn := newTenant(t)
	_ = tn.Activate(testNow) // arch-test:ignore-err - test fixture setup
	tn.PullEvents()
	_ = repo.Add(t.Context(), tn) // arch-test:ignore-err - test fixture setup

	h := command.NewSuspendTenantHandler(repo, platformTenantMembers(), func() time.Time { return testNow })
	err := h.Handle(t.Context(), command.SuspendTenantCommand{
		TenantID: tn.ID(),
		Reason:   "ops-test",
	})
	if !errors.Is(err, command.ErrPlatformTenantUndeletable) {
		t.Fatalf("err = %v, want ErrPlatformTenantUndeletable", err)
	}
	// Defense-in-depth: short-circuit means the aggregate stays Active.
	if tn.Status() != tenant.StatusActive {
		t.Errorf("Status = %v, want Active (guard must short-circuit before transition)", tn.Status())
	}
}

// TestSuspendTenant_GuardErrorWrapped exercises the wrapped-error path:
// a generic ExistsActiveSuperAdmin failure surfaces as
// `"platform-tenant guard: %w"` — operators MUST see the underlying
// driver error, not a silently-swallowed guard.
func TestSuspendTenant_GuardErrorWrapped(t *testing.T) {
	t.Parallel()
	repo := newFakeTenantRepo()
	tn := newTenant(t)
	_ = tn.Activate(testNow) // arch-test:ignore-err - test fixture setup
	tn.PullEvents()
	_ = repo.Add(t.Context(), tn) // arch-test:ignore-err - test fixture setup

	h := command.NewSuspendTenantHandler(repo, boomingPlatformGuard(errBoom), func() time.Time { return testNow })
	err := h.Handle(t.Context(), command.SuspendTenantCommand{
		TenantID: tn.ID(),
		Reason:   "ops-test",
	})
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want chain includes errBoom", err)
	}
	if errors.Is(err, command.ErrPlatformTenantUndeletable) {
		t.Fatal("guard driver error must NOT collapse to ErrPlatformTenantUndeletable")
	}
}

// C5-1: a form loaded at an older company version is refused by every section,
// told the current version, and nothing changes.
func TestUpdateTenantSections_AStaleVersionIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := newFakeTenantRepo()
	tn := newTenant(t)
	if err := repo.Add(ctx, tn); err != nil {
		t.Fatalf("Add: %v", err)
	}
	now := func() time.Time { return testNow }
	stale := tn.Version() + 1

	for name, err := range map[string]error{
		"profile": command.NewUpdateTenantProfileHandler(repo, now).Handle(ctx, command.UpdateTenantProfileCommand{
			TenantID: tn.ID(), ExpectedVersion: &stale, LegalName: "Other Pharma", DisplayName: "Other",
		}),
		"statutory": command.NewUpdateTenantStatutoryHandler(repo, now).Handle(ctx, command.UpdateTenantStatutoryCommand{
			TenantID: tn.ID(), ExpectedVersion: &stale,
		}),
		"admin contact": command.NewUpdateTenantAdminContactHandler(repo, now).Handle(ctx, command.UpdateTenantAdminContactCommand{
			TenantID: tn.ID(), ExpectedVersion: &stale,
		}),
		"settings": command.NewUpdateTenantSettingsHandler(repo, now).Handle(ctx, command.UpdateTenantSettingsCommand{
			TenantID: tn.ID(), ExpectedVersion: &stale, MinLength: 12, MaxFailedAttempts: 5, LockoutMinutes: 15,
		}),
		"display preferences": command.NewUpdateTenantDisplayPreferencesHandler(repo, now).Handle(ctx, command.UpdateTenantDisplayPreferencesCommand{
			TenantID: tn.ID(), ExpectedVersion: &stale, Locale: "en-IN", TimeZone: "Asia/Kolkata", DateFormat: "DD/MM/YYYY", Currency: "INR",
		}),
	} {
		var conflict tenant.VersionConflictError
		if !errors.As(err, &conflict) || conflict.Current != tn.Version() {
			t.Errorf("%s: err = %v, want VersionConflictError with the current version", name, err)
		}
	}
	got, err := repo.GetByID(ctx, tn.ID())
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.LegalName() != "Acme Pharma Pvt Ltd" {
		t.Errorf("a refused edit changed the legal name to %q", got.LegalName())
	}
}

// An address with only some parts filled is refused by name; it must not read as "clear the address".
func TestUpdateTenantAdminContact_APartialAddressIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := newFakeTenantRepo()
	tn := newTenant(t)
	if err := repo.Add(ctx, tn); err != nil {
		t.Fatalf("Add: %v", err)
	}
	handler := command.NewUpdateTenantAdminContactHandler(repo, func() time.Time { return testNow })

	for name, cmd := range map[string]command.UpdateTenantAdminContactCommand{
		"district":   {TenantID: tn.ID(), AddressDistrict: "Pune"},
		"state":      {TenantID: tn.ID(), AddressState: "Maharashtra"},
		"state code": {TenantID: tn.ID(), AddressStateCode: "27"},
	} {
		var part *postaladdress.PartError
		if err := handler.Handle(ctx, cmd); !errors.As(err, &part) || part.Part != postaladdress.PartStreet {
			t.Errorf("%s only: err = %v, want the street refused", name, err)
		}
	}
}
