package role_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"strings"
	"testing"
	"time"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

// newRole builds a fresh Role with reasonable defaults — keeps the
// per-test arrange section short. Used by tests downstream of Task 6
// where the specific id/name/level don't matter.
func newRole(t *testing.T) *role.Role {
	t.Helper()
	r, err := role.New(
		role.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		"Sales Manager",
		false,
		role.HierarchyLevelDefault,
		false,
		testNow,
	)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	return r
}

func TestNew_AcceptsValidInputs(t *testing.T) {
	t.Parallel()
	r, err := role.New(
		role.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		"Sales Manager",
		false, role.HierarchyLevelDefault, false,
		testNow,
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if r.IsSystemDefault() || r.IsSuperAdmin() {
		t.Fatal("non-default flags wrong")
	}
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	if _, ok := events[0].(role.CreatedEvent); !ok {
		t.Fatalf("event type: %T", events[0])
	}
}

func TestNew_RejectsZeroID(t *testing.T) {
	t.Parallel()
	_, err := role.New(role.ID(""), tenancy.ID(ids.NewV7().String()), "X", false, 50, false, testNow)
	if !errors.Is(err, role.ErrInvalid) {
		t.Fatalf("want ErrInvalid got %v", err)
	}
}

func TestNew_RejectsZeroTenantID(t *testing.T) {
	t.Parallel()
	_, err := role.New(role.ID(ids.NewV7().String()), tenancy.ID(""), "X", false, 50, false, testNow)
	if !errors.Is(err, role.ErrInvalid) {
		t.Fatalf("want ErrInvalid got %v", err)
	}
}

func TestNew_RejectsBadName(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"", " ", "a"} {
		_, err := role.New(role.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), n, false, 50, false, testNow)
		if !errors.Is(err, role.ErrInvalid) {
			t.Fatalf("name=%q want ErrInvalid got %v", n, err)
		}
	}
}

func TestNew_RejectsHierarchyOutOfRange(t *testing.T) {
	t.Parallel()
	for _, lvl := range []int{-1, 100, 200} {
		_, err := role.New(role.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), "X", false, lvl, false, testNow)
		if !errors.Is(err, role.ErrInvalid) {
			t.Fatalf("lvl=%d should reject", lvl)
		}
	}
}

func TestRename_TransitionsAndEmits(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	_ = r.PullEvents() // drop CreatedEvent
	if err := r.Rename("Senior Manager", testNow); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if r.Name() != "Senior Manager" {
		t.Fatalf("name: %q", r.Name())
	}
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(role.RenamedEvent)
	if !ok {
		t.Fatalf("event type: %T", events[0])
	}
	if ev.OldName != "Sales Manager" || ev.NewName != "Senior Manager" {
		t.Fatalf("event payload: %+v", ev)
	}
}

func TestRename_IdempotentNoEvent(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	_ = r.PullEvents()
	if err := r.Rename("Sales Manager", testNow); err != nil {
		t.Fatalf("Rename same: %v", err)
	}
	if events := r.PullEvents(); len(events) != 0 {
		t.Fatalf("idempotent rename should emit 0 events, got %d", len(events))
	}
}

func TestRename_TrimsWhitespaceBeforeCompare(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	_ = r.PullEvents()
	if err := r.Rename("  Sales Manager  ", testNow); err != nil {
		t.Fatalf("Rename trimmed-same: %v", err)
	}
	if events := r.PullEvents(); len(events) != 0 {
		t.Fatalf("rename to trimmed-same should emit 0 events, got %d", len(events))
	}
}

func TestRename_RejectsSystemDefault(t *testing.T) {
	t.Parallel()
	r, err := role.New(
		role.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		"TenantAdmin", true, 10, false,
		testNow,
	)
	if err != nil {
		t.Fatalf("New system-default: %v", err)
	}
	if err := r.Rename("Renamed", testNow); !errors.Is(err, role.ErrSystemDefault) {
		t.Fatalf("want ErrSystemDefault, got %v", err)
	}
}

func TestRename_RejectsBadName(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	for _, n := range []string{"", " ", "a"} {
		if err := r.Rename(n, testNow); !errors.Is(err, role.ErrInvalid) {
			t.Fatalf("name=%q: want ErrInvalid got %v", n, err)
		}
	}
}

func TestChangeHierarchyLevel_AcceptsValid(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	if err := r.ChangeHierarchyLevel(20); err != nil {
		t.Fatalf("ChangeHierarchyLevel: %v", err)
	}
	if r.HierarchyLevel() != 20 {
		t.Fatalf("level: got %d want 20", r.HierarchyLevel())
	}
}

func TestChangeHierarchyLevel_IdempotentNoChange(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	if err := r.ChangeHierarchyLevel(role.HierarchyLevelDefault); err != nil {
		t.Fatalf("ChangeHierarchyLevel same: %v", err)
	}
	// HierarchyLevel changes don't emit events (no event type defined
	// for it in this aggregate; mirror of .NET parent which emits no
	// event for level change).
}

func TestChangeHierarchyLevel_RejectsOutOfRange(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	for _, lvl := range []int{-1, 100, 500} {
		if err := r.ChangeHierarchyLevel(lvl); !errors.Is(err, role.ErrInvalid) {
			t.Fatalf("lvl=%d: want ErrInvalid got %v", lvl, err)
		}
	}
}

func TestChangeHierarchyLevel_RejectsSystemDefault(t *testing.T) {
	t.Parallel()
	r, _ := role.New(role.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()),
		"TenantAdmin", true, 10, false, testNow)
	if err := r.ChangeHierarchyLevel(20); !errors.Is(err, role.ErrSystemDefault) {
		t.Fatalf("want ErrSystemDefault got %v", err)
	}
}

func TestGrantPermission_AddsAndEmits(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	_ = r.PullEvents()
	p := permission.FromConstant(permission.IdentityPermissions.Users.View)
	if err := r.GrantPermission(p, testNow); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if !r.HasPermission(p) {
		t.Fatal("HasPermission false after Grant")
	}
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(role.PermissionGrantedEvent)
	if !ok {
		t.Fatalf("event type: %T", events[0])
	}
	if ev.Permission != "identity.users.view" {
		t.Fatalf("event.Permission: %q", ev.Permission)
	}
}

func TestGrantPermission_Idempotent(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.View)
	_ = r.GrantPermission(p, testNow) // arch-test:ignore-err - test fixture setup
	_ = r.PullEvents()
	if err := r.GrantPermission(p, testNow); err != nil {
		t.Fatalf("dup Grant: %v", err)
	}
	if events := r.PullEvents(); len(events) != 0 {
		t.Fatalf("idempotent dup emitted %d events", len(events))
	}
}

func TestGrantPermission_RejectsNil(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	if err := r.GrantPermission(nil, testNow); !errors.Is(err, role.ErrInvalid) {
		t.Fatalf("want ErrInvalid got %v", err)
	}
}

func TestRevokePermission_RemovesAndEmits(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	p := permission.FromConstant(permission.IdentityPermissions.Users.View)
	_ = r.GrantPermission(p, testNow) // arch-test:ignore-err - test fixture setup
	_ = r.PullEvents()
	if err := r.RevokePermission(p, testNow); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if r.HasPermission(p) {
		t.Fatal("HasPermission true after Revoke")
	}
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	if _, ok := events[0].(role.PermissionRevokedEvent); !ok {
		t.Fatalf("event type: %T", events[0])
	}
}

func TestRevokePermission_NotPresentNoEvent(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	_ = r.PullEvents()
	p := permission.FromConstant(permission.IdentityPermissions.Users.View)
	if err := r.RevokePermission(p, testNow); err != nil {
		t.Fatalf("Revoke missing: %v", err)
	}
	if events := r.PullEvents(); len(events) != 0 {
		t.Fatalf("revoke-missing should emit 0 events, got %d", len(events))
	}
}

func TestReplacePermissions_DiffEvents(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	view := permission.FromConstant(permission.IdentityPermissions.Users.View)
	create := permission.FromConstant(permission.IdentityPermissions.Users.Create)
	_ = r.GrantPermission(view, testNow) // arch-test:ignore-err - test fixture setup
	_ = r.PullEvents()

	if err := r.ReplacePermissions([]*permission.Permission{create}, testNow); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if r.HasPermission(view) {
		t.Fatal("view should be revoked")
	}
	if !r.HasPermission(create) {
		t.Fatal("create should be granted")
	}
	events := r.PullEvents()
	if len(events) != 2 {
		t.Fatalf("events: got %d want 2", len(events))
	}
	if _, ok := events[0].(role.PermissionRevokedEvent); !ok {
		t.Fatalf("first event should be Revoked, got %T", events[0])
	}
	if _, ok := events[1].(role.PermissionGrantedEvent); !ok {
		t.Fatalf("second event should be Granted, got %T", events[1])
	}
}

func TestReplacePermissions_EmptyTargetRevokesAll(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	view := permission.FromConstant(permission.IdentityPermissions.Users.View)
	create := permission.FromConstant(permission.IdentityPermissions.Users.Create)
	_ = r.GrantPermission(view, testNow)   // arch-test:ignore-err - test fixture setup
	_ = r.GrantPermission(create, testNow) // arch-test:ignore-err - test fixture setup
	_ = r.PullEvents()

	if err := r.ReplacePermissions(nil, testNow); err != nil {
		t.Fatalf("Replace nil: %v", err)
	}
	if len(r.Permissions()) != 0 {
		t.Fatalf("permissions still present: %+v", r.Permissions())
	}
	events := r.PullEvents()
	if len(events) != 2 {
		t.Fatalf("events: got %d want 2 (both revoked)", len(events))
	}
}

// ADR 0073: a role goes inactive and active again, never deleted. Each transition emits its
// own event once; repeating it is a no-op with no event.
func TestDeactivate_TransitionsAndEmits(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	_ = r.PullEvents()
	if !r.IsActive() {
		t.Fatal("a new role is active")
	}
	if err := r.Deactivate("admin-1", testNow); err != nil {
		t.Fatalf("Deactivate: %v", err)
	}
	if r.IsActive() {
		t.Fatal("still active after Deactivate")
	}
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(role.DeactivatedEvent)
	if !ok || ev.By != "admin-1" {
		t.Fatalf("event: %T %+v, want DeactivatedEvent by admin-1", events[0], events[0])
	}
}

func TestDeactivate_RejectsSystemDefault(t *testing.T) {
	t.Parallel()
	r, _ := role.New(role.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()),
		"TenantAdmin", true, 10, false, testNow)
	if err := r.Deactivate("admin-1", testNow); !errors.Is(err, role.ErrSystemDefault) {
		t.Fatalf("want ErrSystemDefault got %v", err)
	}
	if !r.IsActive() {
		t.Fatal("a refused deactivation must leave the role active")
	}
}

func TestDeactivate_Idempotent(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	if err := r.Deactivate("admin-1", testNow); err != nil {
		t.Fatalf("first Deactivate: %v", err)
	}
	_ = r.PullEvents()
	if err := r.Deactivate("admin-1", testNow); err != nil {
		t.Fatalf("dup Deactivate: %v", err)
	}
	if events := r.PullEvents(); len(events) != 0 {
		t.Fatal("dup Deactivate should emit 0 events")
	}
}

func TestActivate_RestoresAndIsIdempotent(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	_ = r.PullEvents()
	if err := r.Activate("admin-1", testNow); err != nil {
		t.Fatalf("Activate on an active role: %v", err)
	}
	if events := r.PullEvents(); len(events) != 0 {
		t.Fatal("Activate on an active role should emit 0 events")
	}
	if err := r.Deactivate("admin-1", testNow); err != nil {
		t.Fatalf("Deactivate: %v", err)
	}
	_ = r.PullEvents()
	if err := r.Activate("admin-2", testNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if !r.IsActive() {
		t.Fatal("still inactive after Activate")
	}
	events := r.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	if ev, ok := events[0].(role.ActivatedEvent); !ok || ev.By != "admin-2" {
		t.Fatalf("event: %T %+v, want ActivatedEvent by admin-2", events[0], events[0])
	}
}

func TestMutations_RejectWhileInactive(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	_ = r.Deactivate("admin-1", testNow) // arch-test:ignore-err - test fixture setup
	p := permission.FromConstant(permission.IdentityPermissions.Users.View)
	if err := r.Rename("X", testNow); !errors.Is(err, role.ErrInactive) {
		t.Fatalf("Rename while inactive: %v", err)
	}
	if err := r.ChangeHierarchyLevel(20); !errors.Is(err, role.ErrInactive) {
		t.Fatalf("ChangeHierarchyLevel while inactive: %v", err)
	}
	if err := r.GrantPermission(p, testNow); !errors.Is(err, role.ErrInactive) {
		t.Fatalf("Grant while inactive: %v", err)
	}
	if err := r.RevokePermission(p, testNow); !errors.Is(err, role.ErrInactive) {
		t.Fatalf("Revoke while inactive: %v", err)
	}
	if err := r.ReplacePermissions(nil, testNow); !errors.Is(err, role.ErrInactive) {
		t.Fatalf("Replace while inactive: %v", err)
	}
	// Reactivated, the role is editable again.
	_ = r.Activate("admin-1", testNow) // arch-test:ignore-err - test fixture setup
	if err := r.Rename("Renamed", testNow); err != nil {
		t.Fatalf("Rename after reactivation: %v", err)
	}
}

func TestUnmarshalFromDB_RoundTripsAllFields(t *testing.T) {
	t.Parallel()
	view := permission.FromConstant(permission.IdentityPermissions.Users.View)
	rid := role.ID(ids.NewV7().String())
	tid := tenancy.ID(ids.NewV7().String())
	r := role.UnmarshalFromDB(role.Snapshot{
		ID:              rid,
		TenantID:        tid,
		Name:            "Hydrated",
		IsSystemDefault: true,
		IsSuperAdmin:    false,
		HierarchyLevel:  25,
		Permissions:     []*permission.Permission{view},
		IsActive:        true,
	})
	if r.ID() != rid || r.TenantID() != tid {
		t.Fatalf("ids: %q / %q", r.ID(), r.TenantID())
	}
	if r.Name() != "Hydrated" || !r.IsSystemDefault() || r.IsSuperAdmin() {
		t.Fatalf("flags: name=%q sysdef=%v super=%v", r.Name(), r.IsSystemDefault(), r.IsSuperAdmin())
	}
	if r.HierarchyLevel() != 25 {
		t.Fatalf("hierarchy: %d", r.HierarchyLevel())
	}
	if !r.HasPermission(view) {
		t.Fatal("permissions did not round-trip")
	}
}

func TestUnmarshalFromDB_DoesNotEmitEvents(t *testing.T) {
	t.Parallel()
	r := role.UnmarshalFromDB(role.Snapshot{
		ID: role.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()),
		Name: "Hydrated", HierarchyLevel: 50, IsActive: true,
	})
	if events := r.PullEvents(); len(events) != 0 {
		t.Fatalf("UnmarshalFromDB emitted %d events (must be 0 — TDL canon)", len(events))
	}
}

func TestHierarchyConstants(t *testing.T) {
	t.Parallel()
	if role.HierarchyLevelMin != 0 || role.HierarchyLevelMax != 99 ||
		role.HierarchyLevelDefault != 50 || role.HierarchyLevelNoRole != 99 {
		t.Fatal("hierarchy constants drifted from .NET parent")
	}
}

func TestID_IsZero(t *testing.T) {
	t.Parallel()
	if !role.ID("").IsZero() {
		t.Fatal("empty ID should be zero")
	}
	if role.ID("x").IsZero() {
		t.Fatal("non-empty ID should not be zero")
	}
}

func TestParseID_IsTheCanonicalFormOrErrInvalid(t *testing.T) {
	t.Parallel()
	got, err := role.ParseID("0190A000-0000-7000-8000-00000000000A")
	if err != nil || got != role.ID("0190a000-0000-7000-8000-00000000000a") {
		t.Fatalf("ParseID(upper) = %q, %v", got, err)
	}
	for _, bad := range []string{"", " 0190a000-0000-7000-8000-00000000000a", "0190a000-0000-7000-8000-00000000000a\n", "0190a000-0000-7000-8000-00000000000a ", "00000000-0000-0000-0000-000000000000", "nope"} {
		if _, err := role.ParseID(bad); !errors.Is(err, role.ErrInvalid) {
			t.Errorf("ParseID(%q) err = %v, want role.ErrInvalid", bad, err)
		}
	}
}

// ----- ADR 0069 A5: system roles are immutable; level 0 is reserved -----------

func newSystemRole(t *testing.T, perms ...string) *role.Role {
	t.Helper()
	ps := make([]*permission.Permission, 0, len(perms))
	for _, n := range perms {
		ps = append(ps, permission.FromConstant(n))
	}
	r, err := role.NewWithPermissions(role.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()),
		role.SystemRoles.Tenant.CompanyOwner, true, role.HierarchyLevelOwner, false, ps, testNow)
	if err != nil {
		t.Fatalf("NewWithPermissions: %v", err)
	}
	return r
}

func TestNewWithPermissions_SeedsAFixedPermissionSet(t *testing.T) {
	t.Parallel()
	admin := permission.IdentityPermissions.Meta.TenantAdmin
	r := newSystemRole(t, admin, admin) // duplicate dropped
	if got := len(r.Permissions()); got != 1 || !r.HasPermission(permission.FromConstant(admin)) {
		t.Fatalf("permissions = %v, want exactly tenant.admin", r.Permissions())
	}
	if evs := r.PullEvents(); len(evs) != 2 { // Created + one PermissionGranted
		t.Fatalf("events = %d, want 2", len(evs))
	}
}

func TestSystemDefaultRole_RefusesEveryPermissionChange(t *testing.T) {
	t.Parallel()
	admin := permission.IdentityPermissions.Meta.TenantAdmin
	read := permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read)
	r := newSystemRole(t, admin)
	for name, err := range map[string]error{
		"grant":   r.GrantPermission(read, testNow),
		"revoke":  r.RevokePermission(permission.FromConstant(admin), testNow),
		"replace": r.ReplacePermissions(nil, testNow),
	} {
		if !errors.Is(err, role.ErrSystemDefault) {
			t.Errorf("%s: %v, want ErrSystemDefault", name, err)
		}
	}
	if !r.HasPermission(permission.FromConstant(admin)) || len(r.Permissions()) != 1 {
		t.Errorf("a refused change altered the role: %v", r.Permissions())
	}
}

func TestLevelZeroIsReservedToSystemRoles(t *testing.T) {
	t.Parallel()
	id, tid := role.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String())
	if _, err := role.New(id, tid, "Custom Owner", false, 0, false, testNow); !errors.Is(err, role.ErrInvalid) {
		t.Errorf("New level 0 non-system: %v, want ErrInvalid", err)
	}
	if _, err := role.New(id, tid, "System Zero", true, 0, false, testNow); err != nil {
		t.Errorf("New level 0 system: %v", err)
	}
	r := newRole(t)
	if err := r.ChangeHierarchyLevel(0); !errors.Is(err, role.ErrInvalid) {
		t.Errorf("ChangeHierarchyLevel(0): %v, want ErrInvalid", err)
	}
	if r.HierarchyLevel() != role.HierarchyLevelDefault {
		t.Errorf("level changed to %d", r.HierarchyLevel())
	}
}

// The column checks length(name) between 2 and 100 characters; the domain counts
// the same unit, so a one-character Devanagari name (3 bytes) is a refusal, not a
// CHECK violation.
func TestRoleName_IsCountedInCharacters(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in string
		ok bool
	}{
		"1 character (3 bytes)": {"अ", false},
		"2 characters":          {"अब", true},
		"100 characters":        {strings.Repeat("अ", role.NameMaxLength), true},
		"101 characters":        {strings.Repeat("अ", role.NameMaxLength+1), false},
	} {
		_, err := role.New(role.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), tc.in, false, 5, false, testNow)
		if tc.ok != (err == nil) {
			t.Errorf("%s: err = %v, want ok=%v", name, err, tc.ok)
		}
	}
}

var rloName = "Sales" + string(rune(0x202e)) + "Lead"

func TestNew_RefusesANameWithDirectionOverride(t *testing.T) {
	t.Parallel()
	_, err := role.New(role.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), rloName, false, role.HierarchyLevelDefault, false, testNow)
	var he *humantext.Error
	if !errors.Is(err, role.ErrInvalid) || !errors.As(err, &he) || he.Field != "name" {
		t.Fatalf("err = %v, want role.ErrInvalid + humantext.Error for name", err)
	}
}

func TestRename_RefusesAChangedNameButAcceptsAnUnchangedLegacyOne(t *testing.T) {
	t.Parallel()
	legacy := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()),
		Name: rloName, HierarchyLevel: role.HierarchyLevelDefault, CreatedAt: testNow, IsActive: true})
	if err := legacy.Rename(rloName, testNow); err != nil {
		t.Fatalf("an unchanged legacy name must be accepted: %v", err)
	}
	err := legacy.Rename(rloName+"x", testNow)
	if !errors.Is(err, role.ErrInvalid) || !errors.Is(err, humantext.ErrInvalidCharacters) {
		t.Fatalf("changed name: err = %v", err)
	}
	if legacy.Name() != rloName {
		t.Fatal("a refused rename must change nothing")
	}
}
