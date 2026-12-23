package tenant_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pan"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/common/postaladdress"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

// testNow is the deterministic clock value passed to all domain factories and mutators.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func mustEmail(t *testing.T, raw string) email.Address {
	t.Helper()
	e, err := email.New(raw)
	if err != nil {
		t.Fatalf("mustEmail(%q): %v", raw, err)
	}
	return e
}

func mustSlug(t *testing.T, raw string) slug.Slug {
	t.Helper()
	s, err := slug.New(raw)
	if err != nil {
		t.Fatalf("mustSlug(%q): %v", raw, err)
	}
	return s
}

func newID(t *testing.T) tenancy.ID {
	t.Helper()
	return tenancy.ID(ids.NewV7().String())
}

// ----- Factory: NewTenant ---------------------------------------------------

func TestNewTenant_AcceptsValidInputs(t *testing.T) {
	t.Parallel()

	id := newID(t)
	s := mustSlug(t, "acme-pharma")
	e := mustEmail(t, "admin@acme.example")

	tn, err := tenant.New(id, s, "Acme Pharma Pvt Ltd", "Acme Pharma", e, testNow)
	if err != nil {
		t.Fatalf("New: unexpected error %v", err)
	}
	if tn == nil {
		t.Fatal("New: returned nil")
	}
	if tn.ID() != id {
		t.Errorf("ID() = %v, want %v", tn.ID(), id)
	}
	if !tn.Slug().Equal(s) {
		t.Errorf("Slug() = %v, want %v", tn.Slug(), s)
	}
	if tn.LegalName() != "Acme Pharma Pvt Ltd" {
		t.Errorf("LegalName() = %q", tn.LegalName())
	}
	if tn.DisplayName() != "Acme Pharma" {
		t.Errorf("DisplayName() = %q", tn.DisplayName())
	}
	// Admin email accessor removed in migration 20260507000008; the aggregate
	// no longer stores it. RegisteredEvent still carries it as a point-in-time
	// fact (see TestNewTenant_EmitsTenantRegisteredEvent).
	_ = e
	if tn.Status() != tenant.StatusPending {
		t.Errorf("Status() = %v, want StatusPending", tn.Status())
	}
	if !tn.CreatedAt().Equal(testNow) {
		t.Errorf("CreatedAt() = %v, want testNow", tn.CreatedAt())
	}
}

func TestNewTenant_EmitsTenantRegisteredEvent(t *testing.T) {
	t.Parallel()

	id := newID(t)
	tn, err := tenant.New(id, mustSlug(t, "acme"), "Acme", "Acme", mustEmail(t, "a@b.io"), testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	reg, ok := events[0].(tenant.RegisteredEvent)
	if !ok {
		t.Fatalf("event[0] type = %T, want RegisteredEvent", events[0])
	}
	if reg.TenantID != id {
		t.Errorf("event TenantID = %v, want %v", reg.TenantID, id)
	}
}

func TestNewTenant_RejectsZeroID(t *testing.T) {
	t.Parallel()
	_, err := tenant.New(tenancy.ID(""), mustSlug(t, "acme"), "L", "D", mustEmail(t, "a@b.io"), testNow)
	if err == nil {
		t.Fatal("expected error on zero ID")
	}
	if errs.KindOf(err) != errs.KindInvalidInput {
		t.Errorf("Kind = %v, want KindInvalidInput", errs.KindOf(err))
	}
}

func TestNewTenant_RejectsZeroSlug(t *testing.T) {
	t.Parallel()
	_, err := tenant.New(newID(t), slug.Slug{}, "L", "D", mustEmail(t, "a@b.io"), testNow)
	if err == nil {
		t.Fatal("expected error on zero slug")
	}
}

func TestNewTenant_RejectsEmptyLegalName(t *testing.T) {
	t.Parallel()
	_, err := tenant.New(newID(t), mustSlug(t, "acme"), "", "D", mustEmail(t, "a@b.io"), testNow)
	if err == nil {
		t.Fatal("expected error on empty legal name")
	}
}

func TestNewTenant_RejectsEmptyDisplayName(t *testing.T) {
	t.Parallel()
	_, err := tenant.New(newID(t), mustSlug(t, "acme"), "L", "", mustEmail(t, "a@b.io"), testNow)
	if err == nil {
		t.Fatal("expected error on empty display name")
	}
}

func TestNewTenant_RejectsLegalNameTooLong(t *testing.T) {
	t.Parallel()
	long := string(make([]byte, 300))
	_, err := tenant.New(newID(t), mustSlug(t, "acme"), long, "D", mustEmail(t, "a@b.io"), testNow)
	if err == nil {
		t.Fatal("expected error on overlong legal name")
	}
}

func TestNewTenant_RejectsZeroEmail(t *testing.T) {
	t.Parallel()
	_, err := tenant.New(newID(t), mustSlug(t, "acme"), "L", "D", email.Address{}, testNow)
	if err == nil {
		t.Fatal("expected error on zero email")
	}
}

// ----- State transitions: Activate ------------------------------------------

// ----- UpdateProfile --------------------------------------------------------

func TestUpdateProfile_ChangesNamesAndEmits(t *testing.T) {
	t.Parallel()

	tn := newPendingTenant(t)
	_ = tn.PullEvents()

	if err := tn.UpdateProfile("New Acme Pharma Pvt Ltd", "Acme New", testNow); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if tn.LegalName() != "New Acme Pharma Pvt Ltd" {
		t.Errorf("LegalName = %q", tn.LegalName())
	}
	if tn.DisplayName() != "Acme New" {
		t.Errorf("DisplayName = %q", tn.DisplayName())
	}

	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(tenant.ProfileUpdatedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want ProfileUpdatedEvent", events[0])
	}
	if ev.OldLegalName != "Acme Pharma" || ev.NewLegalName != "New Acme Pharma Pvt Ltd" {
		t.Errorf("OLD/NEW legal mismatch: %+v", ev)
	}
	if ev.OldDisplayName != "Acme" || ev.NewDisplayName != "Acme New" {
		t.Errorf("OLD/NEW display mismatch: %+v", ev)
	}
}

func TestUpdateProfile_NoOp_WhenUnchanged(t *testing.T) {
	t.Parallel()
	tn := newPendingTenant(t)
	_ = tn.PullEvents()
	if err := tn.UpdateProfile(tn.LegalName(), tn.DisplayName(), testNow); err != nil {
		t.Fatalf("UpdateProfile noop: %v", err)
	}
	if got := tn.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events, got %d", len(got))
	}
}

func TestUpdateProfile_RejectsEmptyAndOverlong(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		legalName   string
		displayName string
	}{
		{"empty legal", "", "Display"},
		{"empty display", "Legal", ""},
		{"whitespace legal", "   ", "Display"},
		{"whitespace display", "Legal", "  "},
		{"legal too long", string(make([]byte, 201)), "Display"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tn := newPendingTenant(t)
			err := tn.UpdateProfile(tc.legalName, tc.displayName, testNow)
			if !errors.Is(err, tenant.ErrInvalid) {
				t.Errorf("expected ErrInvalid, got %v", err)
			}
		})
	}
}

func TestUpdateProfile_AllowedOnSuspendedTenant(t *testing.T) {
	t.Parallel()
	tn := newSuspendedTenant(t)
	_ = tn.PullEvents()
	if err := tn.UpdateProfile("Renamed Pharma", "Renamed", testNow); err != nil {
		t.Errorf("UpdateProfile on suspended tenant: %v", err)
	}
}

func TestActivate_FromPending_TransitionsToActive(t *testing.T) {
	t.Parallel()

	tn := newPendingTenant(t)
	_ = tn.PullEvents()

	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if tn.Status() != tenant.StatusActive {
		t.Errorf("Status() = %v, want StatusActive", tn.Status())
	}
	if !tn.ActivatedAt().Equal(testNow) {
		t.Errorf("ActivatedAt() = %v, want testNow", tn.ActivatedAt())
	}

	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if _, ok := events[0].(tenant.ActivatedEvent); !ok {
		t.Errorf("event[0] = %T, want ActivatedEvent", events[0])
	}
}

func TestActivate_FromActive_NoOp(t *testing.T) {
	t.Parallel()

	tn := newActiveTenant(t)
	_ = tn.PullEvents()

	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("Activate (idempotent): %v", err)
	}
	if got := tn.PullEvents(); len(got) != 0 {
		t.Errorf("expected no event on idempotent activate, got %d", len(got))
	}
}

func TestActivate_FromSuspended_TransitionsToActive(t *testing.T) {
	t.Parallel()

	tn := newSuspendedTenant(t)
	_ = tn.PullEvents()

	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if tn.Status() != tenant.StatusActive {
		t.Errorf("Status() = %v, want StatusActive", tn.Status())
	}
	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if _, ok := events[0].(tenant.ActivatedEvent); !ok {
		t.Errorf("event[0] = %T, want ActivatedEvent", events[0])
	}
}

// ----- State transitions: Suspend -------------------------------------------

func TestSuspend_FromActive_TransitionsToSuspended(t *testing.T) {
	t.Parallel()

	tn := newActiveTenant(t)
	_ = tn.PullEvents()

	if err := tn.Suspend("payment overdue 30 days", testNow); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if tn.Status() != tenant.StatusSuspended {
		t.Errorf("Status() = %v, want StatusSuspended", tn.Status())
	}
	if !tn.SuspendedAt().Equal(testNow) {
		t.Errorf("SuspendedAt() = %v, want testNow", tn.SuspendedAt())
	}

	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	susp, ok := events[0].(tenant.SuspendedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want SuspendedEvent", events[0])
	}
	if susp.Reason != "payment overdue 30 days" {
		t.Errorf("event reason = %q", susp.Reason)
	}
}

func TestSuspend_FromPending_TransitionsToSuspended(t *testing.T) {
	t.Parallel()

	tn := newPendingTenant(t)
	_ = tn.PullEvents()

	if err := tn.Suspend("flagged at signup", testNow); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if tn.Status() != tenant.StatusSuspended {
		t.Errorf("Status() = %v, want StatusSuspended", tn.Status())
	}
}

func TestSuspend_FromSuspended_NoOp(t *testing.T) {
	t.Parallel()

	tn := newSuspendedTenant(t)
	_ = tn.PullEvents()

	if err := tn.Suspend("repeat", testNow); err != nil {
		t.Fatalf("Suspend (idempotent): %v", err)
	}
	if got := tn.PullEvents(); len(got) != 0 {
		t.Errorf("expected no event on idempotent suspend, got %d", len(got))
	}
}

func TestSuspend_RejectsEmptyReason(t *testing.T) {
	t.Parallel()

	tn := newActiveTenant(t)
	if err := tn.Suspend("", testNow); err == nil {
		t.Fatal("expected error on empty reason")
	}
}

// ----- PullEvents -----------------------------------------------------------

func TestPullEvents_DrainsAndClears(t *testing.T) {
	t.Parallel()

	tn := newPendingTenant(t)
	first := tn.PullEvents()
	second := tn.PullEvents()

	if len(first) != 1 {
		t.Fatalf("first PullEvents: got %d, want 1", len(first))
	}
	if len(second) != 0 {
		t.Fatalf("second PullEvents: got %d, want 0 (drained)", len(second))
	}
}

// ----- Re-hydration: UnmarshalFromDB ----------------------------------------

func TestUnmarshalFromDB_DoesNotValidate(t *testing.T) {
	t.Parallel()
	// Re-hydration must accept data the factory would reject: data valid when
	// stored must survive even if invariants later tighten.
	tn := tenant.UnmarshalFromDB(tenant.Snapshot{
		ID:          tenancy.ID("not-a-real-uuid"), // factory would reject
		Slug:        slug.Slug{},                   // factory would reject
		LegalName:   "",                            // factory would reject
		DisplayName: "",                            // factory would reject
		Status:      tenant.StatusActive,
		CreatedAt:   time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if tn == nil {
		t.Fatal("UnmarshalFromDB returned nil")
	}
	if tn.Status() != tenant.StatusActive {
		t.Errorf("Status preserved? got %v", tn.Status())
	}
}

func TestUnmarshalFromDB_DoesNotEmitEvents(t *testing.T) {
	t.Parallel()
	tn := tenant.UnmarshalFromDB(tenant.Snapshot{
		ID:          tenancy.ID("019df708-f642-7f66-b73b-c7919f2447cb"),
		Slug:        slug.Slug{},
		LegalName:   "Acme",
		DisplayName: "Acme",
		Status:      tenant.StatusActive,
		CreatedAt:   time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if got := tn.PullEvents(); len(got) != 0 {
		t.Errorf("re-hydration emitted %d events, want 0", len(got))
	}
}

// ----- Sentinel errors -----------------------------------------------------

func TestErrInvalid_IsClassified(t *testing.T) {
	t.Parallel()
	_, err := tenant.New(tenancy.ID(""), mustSlug(t, "acme"), "L", "D", mustEmail(t, "a@b.io"), testNow)
	if !errors.Is(err, tenant.ErrInvalid) {
		t.Fatalf("expected errors.Is(_, ErrInvalid), got %v", err)
	}
}

// ----- UpdateStatutory ------------------------------------------------------

func mustGST(t *testing.T, raw string) gst.Number {
	t.Helper()
	g, err := gst.New(raw)
	if err != nil {
		t.Fatalf("gst.New(%q): %v", raw, err)
	}
	return g
}

func mustPAN(t *testing.T, raw string) pan.Number {
	t.Helper()
	p, err := pan.New(raw)
	if err != nil {
		t.Fatalf("pan.New(%q): %v", raw, err)
	}
	return p
}

func TestNewStatutory_RejectsGSTPANMismatch(t *testing.T) {
	t.Parallel()
	g := mustGST(t, "29ABCPE1234F1Z5") // embedded PAN: ABCPE1234F
	p := mustPAN(t, "ZZZPZ9999G")      // different PAN, P at position 4
	_, err := tenant.NewStatutory(g, p)
	if !errors.Is(err, tenant.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
	// The refusal names the field a form must mark, with a stable code, and never
	// echoes either number.
	var he *humantext.Error
	if !errors.As(err, &he) || he.Field != "pan_number" || he.WireCode() != tenant.CodeGSTINPANMismatch {
		t.Fatalf("mismatch must be a field error pan_number / %s, got %v", tenant.CodeGSTINPANMismatch, err)
	}
	if tenant.CodeGSTINPANMismatch != "gstin_pan_mismatch" {
		t.Errorf("wire code = %q, want gstin_pan_mismatch (the web matches it)", tenant.CodeGSTINPANMismatch)
	}
	if msg := err.Error(); strings.Contains(msg, "ABCPE1234F") || strings.Contains(msg, "ZZZPZ9999G") || strings.Contains(msg, "characters") {
		t.Errorf("message %q must not echo a number nor claim a character problem", msg)
	}
}

func TestNewStatutory_AcceptsMatchedGSTPAN(t *testing.T) {
	t.Parallel()
	g := mustGST(t, "29ABCPE1234F1Z5")
	p := mustPAN(t, "ABCPE1234F")
	s, err := tenant.NewStatutory(g, p)
	if err != nil {
		t.Fatalf("NewStatutory: %v", err)
	}
	if !s.GST().Equal(g) {
		t.Error("GST not stored")
	}
	if !s.PAN().Equal(p) {
		t.Error("PAN not stored")
	}
}

func TestUpdateStatutory_FirstDeclaration_EmitsEvent(t *testing.T) {
	t.Parallel()

	tn := newActiveTenant(t)
	_ = tn.PullEvents()

	s, _ := tenant.NewStatutory(
		mustGST(t, "29ABCPE1234F1Z5"),
		mustPAN(t, "ABCPE1234F"),
	)
	if err := tn.UpdateStatutory(s, testNow); err != nil {
		t.Fatalf("UpdateStatutory: %v", err)
	}
	if !tn.Statutory().Equal(s) {
		t.Error("Statutory not stored")
	}

	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(tenant.StatutoryUpdatedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want StatutoryUpdatedEvent", events[0])
	}
	if !ev.OldStatutory.IsZero() {
		t.Error("OldStatutory should be zero on first declaration")
	}
	if !ev.NewStatutory.Equal(s) {
		t.Error("NewStatutory mismatch")
	}
}

func TestUpdateStatutory_NoOp_WhenUnchanged(t *testing.T) {
	t.Parallel()
	tn := newActiveTenant(t)
	s, _ := tenant.NewStatutory(
		mustGST(t, "29ABCPE1234F1Z5"),
		mustPAN(t, "ABCPE1234F"),
	)
	_ = tn.UpdateStatutory(s, testNow) // arch-test:ignore-err - test fixture setup
	_ = tn.PullEvents()

	if err := tn.UpdateStatutory(s, testNow); err != nil {
		t.Fatalf("UpdateStatutory noop: %v", err)
	}
	if got := tn.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events, got %d", len(got))
	}
}

func TestUpdateStatutory_AllowedInAllNonTerminalStatuses(t *testing.T) {
	t.Parallel()
	s, _ := tenant.NewStatutory(mustGST(t, "29ABCPE1234F1Z5"), mustPAN(t, "ABCPE1234F"))
	for _, factory := range []struct {
		name string
		fn   func(*testing.T) *tenant.Tenant
	}{
		{"pending", newPendingTenant},
		{"active", newActiveTenant},
		{"suspended", newSuspendedTenant},
	} {
		t.Run(factory.name, func(t *testing.T) {
			t.Parallel()
			tn := factory.fn(t)
			if err := tn.UpdateStatutory(s, testNow); err != nil {
				t.Errorf("UpdateStatutory on %s tenant: %v", factory.name, err)
			}
		})
	}
}

// ----- UpdateAdminContact ---------------------------------------------------

func mustPhone(t *testing.T, raw string) phone.Number {
	t.Helper()
	p, err := phone.New(raw)
	if err != nil {
		t.Fatalf("phone.New(%q): %v", raw, err)
	}
	return p
}

func mustAddress(t *testing.T) postaladdress.Address {
	t.Helper()
	a, err := postaladdress.New("123 MG Road", "Bangalore", "Bangalore Urban", "Karnataka", "KA", "560001")
	if err != nil {
		t.Fatalf("postaladdress.New: %v", err)
	}
	return a
}

func TestUpdateAdminContact_FirstDeclaration_EmitsEvent(t *testing.T) {
	t.Parallel()

	tn := newActiveTenant(t)
	_ = tn.PullEvents()

	c := tenant.NewAdminContact(mustPhone(t, "+919876543210"), mustAddress(t))
	if err := tn.UpdateAdminContact(c, testNow); err != nil {
		t.Fatalf("UpdateAdminContact: %v", err)
	}
	if !tn.AdminContact().Equal(c) {
		t.Error("AdminContact not stored")
	}

	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(tenant.AdminContactUpdatedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want AdminContactUpdatedEvent", events[0])
	}
	if !ev.OldAdminContact.IsZero() {
		t.Error("OldAdminContact should be zero on first declaration")
	}
	if !ev.NewAdminContact.Equal(c) {
		t.Error("NewAdminContact mismatch")
	}
}

func TestUpdateAdminContact_NoOp_WhenUnchanged(t *testing.T) {
	t.Parallel()
	tn := newActiveTenant(t)
	c := tenant.NewAdminContact(mustPhone(t, "+919876543210"), mustAddress(t))
	_ = tn.UpdateAdminContact(c, testNow) // arch-test:ignore-err - test fixture setup
	_ = tn.PullEvents()

	if err := tn.UpdateAdminContact(c, testNow); err != nil {
		t.Fatalf("UpdateAdminContact noop: %v", err)
	}
	if got := tn.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events, got %d", len(got))
	}
}

func TestUpdateAdminContact_PartialUpdate(t *testing.T) {
	t.Parallel()
	// Phone only, address zero — tenant's postal address is simply "not declared".
	tn := newActiveTenant(t)
	c := tenant.NewAdminContact(mustPhone(t, "+919876543210"), postaladdress.Address{})
	if err := tn.UpdateAdminContact(c, testNow); err != nil {
		t.Fatalf("UpdateAdminContact phone-only: %v", err)
	}
	if !tn.AdminContact().Phone().Equal(mustPhone(t, "+919876543210")) {
		t.Error("phone not stored")
	}
	if !tn.AdminContact().Address().IsZero() {
		t.Error("address should be zero")
	}
}

// ----- UpdateSettings -------------------------------------------------------

func TestNewPasswordPolicy_AcceptsValid(t *testing.T) {
	t.Parallel()
	p, err := tenant.NewPasswordPolicy(12, true, true, true, true, 5, 15)
	if err != nil {
		t.Fatalf("NewPasswordPolicy: %v", err)
	}
	if p.MinLength() != 12 {
		t.Errorf("MinLength = %d", p.MinLength())
	}
	if p.MaxFailedAttempts() != 5 {
		t.Errorf("MaxFailedAttempts = %d", p.MaxFailedAttempts())
	}
	if !p.RequireUppercase() || !p.RequireLowercase() || !p.RequireDigit() || !p.RequireSymbol() {
		t.Error("char-class flags not set")
	}
}

func TestNewPasswordPolicy_RejectsBelowFloors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		minLength         int
		maxFailedAttempts int
		lockoutMinutes    int
	}{
		{"minLength below NIST floor", 7, 5, 15},
		{"minLength too high", 200, 5, 15},
		{"maxFailedAttempts too low", 12, 2, 15},
		{"maxFailedAttempts too high", 12, 100, 15},
		{"lockout negative", 12, 5, -1},
		{"lockout > 24h", 12, 5, 1500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tenant.NewPasswordPolicy(tc.minLength, true, true, true, true, tc.maxFailedAttempts, tc.lockoutMinutes)
			if !errors.Is(err, tenant.ErrInvalid) {
				t.Errorf("expected ErrInvalid, got %v", err)
			}
		})
	}
}

func TestDefaultPasswordPolicy_MeetsAllFloors(t *testing.T) {
	t.Parallel()
	d := tenant.DefaultPasswordPolicy()
	if d.MinLength() < 8 || d.MaxFailedAttempts() < 3 || d.LockoutMinutes() < 0 {
		t.Errorf("default policy below floors: %+v", d)
	}
	if d.IsZero() {
		t.Error("default should not be zero")
	}
}

func TestUpdateSettings_FirstDeclaration_EmitsEvent(t *testing.T) {
	t.Parallel()

	tn := newActiveTenant(t)
	_ = tn.PullEvents()

	pol := tenant.DefaultPasswordPolicy()
	s := tenant.NewSettings(pol)
	if err := tn.UpdateSettings(s, testNow); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if !tn.Settings().Equal(s) {
		t.Error("Settings not stored")
	}

	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(tenant.SettingsUpdatedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want SettingsUpdatedEvent", events[0])
	}
	if !ev.OldSettings.IsZero() {
		t.Error("OldSettings should be zero on first declaration")
	}
	if !ev.NewSettings.Equal(s) {
		t.Error("NewSettings mismatch")
	}
}

func TestUpdateSettings_NoOp_WhenUnchanged(t *testing.T) {
	t.Parallel()
	tn := newActiveTenant(t)
	s := tenant.NewSettings(tenant.DefaultPasswordPolicy())
	_ = tn.UpdateSettings(s, testNow) // arch-test:ignore-err - test fixture setup
	_ = tn.PullEvents()
	if err := tn.UpdateSettings(s, testNow); err != nil {
		t.Fatalf("UpdateSettings noop: %v", err)
	}
	if got := tn.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events, got %d", len(got))
	}
}

// ----- UpdateDisplayPreferences ---------------------------------------------

func TestNewDisplayPreferences_AcceptsValid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		locale string
		tz     string
		fmt    string
		curr   string
	}{
		{"india default", "en-IN", "Asia/Kolkata", "DD-MMM-YYYY", "INR"},
		{"hindi", "hi-IN", "Asia/Kolkata", "DD/MM/YYYY", "INR"},
		{"us", "en-US", "America/New_York", "MM/DD/YYYY", "USD"},
		{"locale no region", "en", "UTC", "YYYY-MM-DD", "USD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := tenant.NewDisplayPreferences(tc.locale, tc.tz, tc.fmt, tc.curr)
			if err != nil {
				t.Fatalf("NewDisplayPreferences(%q,%q,%q,%q): %v", tc.locale, tc.tz, tc.fmt, tc.curr, err)
			}
			if d.Locale() != tc.locale || d.TimeZone() != tc.tz || d.DateFormat() != tc.fmt || d.Currency() != tc.curr {
				t.Errorf("round-trip mismatch: %+v", d)
			}
		})
	}
}

func TestNewDisplayPreferences_RejectsInvalid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		locale string
		tz     string
		fmt    string
		curr   string
	}{
		{"empty locale", "", "Asia/Kolkata", "DD-MMM-YYYY", "INR"},
		{"empty tz", "en-IN", "", "DD-MMM-YYYY", "INR"},
		{"empty format", "en-IN", "Asia/Kolkata", "", "INR"},
		{"empty currency", "en-IN", "Asia/Kolkata", "DD-MMM-YYYY", ""},
		{"locale uppercase primary", "EN-IN", "Asia/Kolkata", "DD-MMM-YYYY", "INR"},
		{"locale region lowercase", "en-in", "Asia/Kolkata", "DD-MMM-YYYY", "INR"},
		{"tz not iana", "en-IN", "Mars/Olympus", "DD-MMM-YYYY", "INR"},
		{"currency lowercase", "en-IN", "Asia/Kolkata", "DD-MMM-YYYY", "inr"},
		{"currency 2 letters", "en-IN", "Asia/Kolkata", "DD-MMM-YYYY", "IN"},
		{"currency 4 letters", "en-IN", "Asia/Kolkata", "DD-MMM-YYYY", "INRX"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tenant.NewDisplayPreferences(tc.locale, tc.tz, tc.fmt, tc.curr)
			if !errors.Is(err, tenant.ErrInvalid) {
				t.Errorf("expected ErrInvalid, got %v", err)
			}
		})
	}
}

func TestDefaultDisplayPreferences_IsIndiaTuned(t *testing.T) {
	t.Parallel()
	d := tenant.DefaultDisplayPreferences()
	if d.Locale() != "en-IN" || d.TimeZone() != "Asia/Kolkata" || d.Currency() != "INR" {
		t.Errorf("default preferences not India-tuned: %+v", d)
	}
	if d.IsZero() {
		t.Error("default should not be zero")
	}
}

func TestUpdateDisplayPreferences_FirstDeclaration_EmitsEvent(t *testing.T) {
	t.Parallel()

	tn := newActiveTenant(t)
	_ = tn.PullEvents()

	d := tenant.DefaultDisplayPreferences()
	if err := tn.UpdateDisplayPreferences(d, testNow); err != nil {
		t.Fatalf("UpdateDisplayPreferences: %v", err)
	}
	if !tn.DisplayPreferences().Equal(d) {
		t.Error("DisplayPreferences not stored")
	}

	events := tn.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(tenant.DisplayPreferencesUpdatedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want DisplayPreferencesUpdatedEvent", events[0])
	}
	if !ev.OldDisplayPreferences.IsZero() {
		t.Error("Old should be zero on first declaration")
	}
	if !ev.NewDisplayPreferences.Equal(d) {
		t.Error("NewDisplayPreferences mismatch")
	}
}

func TestUpdateDisplayPreferences_NoOp_WhenUnchanged(t *testing.T) {
	t.Parallel()
	tn := newActiveTenant(t)
	d := tenant.DefaultDisplayPreferences()
	_ = tn.UpdateDisplayPreferences(d, testNow) // arch-test:ignore-err - test fixture setup
	_ = tn.PullEvents()
	if err := tn.UpdateDisplayPreferences(d, testNow); err != nil {
		t.Fatalf("UpdateDisplayPreferences noop: %v", err)
	}
	if got := tn.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events, got %d", len(got))
	}
}

// ----- Helpers --------------------------------------------------------------

func newPendingTenant(t *testing.T) *tenant.Tenant {
	t.Helper()
	tn, err := tenant.New(newID(t), mustSlug(t, "acme"), "Acme Pharma", "Acme", mustEmail(t, "a@acme.io"), testNow)
	if err != nil {
		t.Fatalf("newPendingTenant: %v", err)
	}
	return tn
}

func newActiveTenant(t *testing.T) *tenant.Tenant {
	t.Helper()
	tn := newPendingTenant(t)
	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("newActiveTenant.Activate: %v", err)
	}
	return tn
}

func newSuspendedTenant(t *testing.T) *tenant.Tenant {
	t.Helper()
	tn := newActiveTenant(t)
	if err := tn.Suspend("test", testNow); err != nil {
		t.Fatalf("newSuspendedTenant.Suspend: %v", err)
	}
	return tn
}

func TestParseID_IsTheCanonicalFormOrErrInvalid(t *testing.T) {
	t.Parallel()
	got, err := tenant.ParseID("0190A000-0000-7000-8000-00000000000A")
	if err != nil || got != tenancy.ID("0190a000-0000-7000-8000-00000000000a") {
		t.Fatalf("ParseID(upper) = %q, %v", got, err)
	}
	for _, bad := range []string{"", " 0190a000-0000-7000-8000-00000000000a", "0190a000-0000-7000-8000-00000000000a\n", "00000000-0000-0000-0000-000000000000", "nope"} {
		if _, err := tenant.ParseID(bad); !errors.Is(err, tenant.ErrInvalid) {
			t.Errorf("ParseID(%q) err = %v, want tenant.ErrInvalid", bad, err)
		}
	}
}

func TestSuspend_ReasonsAreStoredTrimmedAndReplaysStayIdempotent(t *testing.T) {
	t.Parallel()
	tn := newActiveTenant(t)
	_ = tn.PullEvents()
	if err := tn.Suspend("  payment overdue  ", testNow); err != nil {
		t.Fatal(err)
	}
	if s, ok := tn.PullEvents()[0].(tenant.SuspendedEvent); !ok || s.Reason != "payment overdue" {
		t.Errorf("suspension event = %#v, want the reason trimmed", s)
	}
}

func TestNew_CompanyNamesAreTrimmedBeforeTheyAreMeasuredAndStoredTrimmed(t *testing.T) {
	t.Parallel()
	tn, err := tenant.New(newID(t), mustSlug(t, "trimco"), "  Acme Pharma Pvt Ltd ", "\tAcme  ", mustEmail(t, "a@acme.io"), testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if tn.LegalName() != "Acme Pharma Pvt Ltd" || tn.DisplayName() != "Acme" {
		t.Errorf("names = %q / %q, want them trimmed", tn.LegalName(), tn.DisplayName())
	}
	if reg, ok := tn.PullEvents()[0].(tenant.RegisteredEvent); !ok || reg.LegalName != "Acme Pharma Pvt Ltd" || reg.DisplayName != "Acme" {
		t.Errorf("registered event = %#v, want the trimmed names", reg)
	}
	two := strings.Repeat("b", 200)
	if _, err := tenant.New(newID(t), mustSlug(t, "trimco2"), "  "+two+"  ", "X", mustEmail(t, "a@acme.io"), testNow); err != nil {
		t.Errorf("200 characters padded with spaces was refused: %v", err)
	}
	if _, err := tenant.New(newID(t), mustSlug(t, "trimco3"), two+"b", "X", mustEmail(t, "a@acme.io"), testNow); err == nil {
		t.Error("201 characters was accepted")
	}
}

func TestUpdateProfile_CompanyNamesAreTrimmedAndAnUnchangedStoredValueStaysAccepted(t *testing.T) {
	t.Parallel()
	legacy := tenant.UnmarshalFromDB(tenant.Snapshot{ID: newID(t), Slug: mustSlug(t, "legacyco"), LegalName: " Old Legal ", DisplayName: "Old ", Status: tenant.StatusActive, CreatedAt: testNow})
	if err := legacy.UpdateProfile(" Old Legal ", "Old ", testNow); err != nil {
		t.Fatalf("re-sending the stored values: %v", err)
	}
	if got := legacy.PullEvents(); len(got) != 0 {
		t.Errorf("an untouched save emitted %d events", len(got))
	}
	if err := legacy.UpdateProfile("Old Legal", "Old", testNow); err != nil || len(legacy.PullEvents()) != 0 {
		t.Errorf("a re-send that differs only by padding: err %v, or an event", err)
	}
	if err := legacy.UpdateProfile("  New Legal  ", " New ", testNow); err != nil {
		t.Fatal(err)
	}
	if legacy.LegalName() != "New Legal" || legacy.DisplayName() != "New" {
		t.Errorf("names = %q / %q, want them trimmed", legacy.LegalName(), legacy.DisplayName())
	}
}

// The columns check length() <= 200, which counts characters; so does the domain.
// 200 Devanagari letters are 600 bytes and must be accepted, 201 refused.
func TestTenantNames_AreCountedInCharacters(t *testing.T) {
	t.Parallel()
	ok, over := strings.Repeat("अ", 200), strings.Repeat("अ", 201)
	if _, err := tenant.New(newID(t), mustSlug(t, "hindi-co"), ok, ok, mustEmail(t, "a@b.io"), testNow); err != nil {
		t.Fatalf("200 characters (600 bytes) refused on create: %v", err)
	}
	for field, args := range map[string][2]string{"legal_name": {over, "D"}, "display_name": {"L", over}} {
		if _, err := tenant.New(newID(t), mustSlug(t, "hindi-co"), args[0], args[1], mustEmail(t, "a@b.io"), testNow); !errors.Is(err, tenant.ErrInvalid) {
			t.Errorf("create with 201-character %s: err = %v, want ErrInvalid", field, err)
		}
	}
	tn, err := tenant.New(newID(t), mustSlug(t, "hindi-co"), "L", "D", mustEmail(t, "a@b.io"), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.UpdateProfile(ok, ok, testNow); err != nil {
		t.Fatalf("200 characters refused on update: %v", err)
	}
	if err := tn.UpdateProfile(over, ok, testNow); !errors.Is(err, tenant.ErrInvalid) {
		t.Errorf("update with a 201-character legal name: err = %v", err)
	}
	if err := tn.UpdateProfile(ok, over, testNow); !errors.Is(err, tenant.ErrInvalid) {
		t.Errorf("update with a 201-character display name: err = %v", err)
	}
}

// An unchanged stored name is not measured again (only a changed one is), but a
// changed one that is still over the cap is refused.
func TestUpdateProfile_OnlyAChangedOverlongNameIsRefused(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 250)
	fresh := func() *tenant.Tenant {
		return tenant.UnmarshalFromDB(tenant.Snapshot{ID: newID(t), Slug: mustSlug(t, "long-co"), LegalName: long, DisplayName: long, Status: tenant.StatusActive})
	}
	tn := fresh()
	if err := tn.UpdateProfile(long, long, testNow); err != nil {
		t.Fatalf("re-sending the stored over-long names: %v", err)
	}
	tn = fresh()
	if err := tn.UpdateProfile(long, "Short", testNow); err != nil {
		t.Fatalf("changing only the display name beside an over-long legal name: %v", err)
	}
	tn = fresh()
	if err := tn.UpdateProfile("Short", long, testNow); err != nil {
		t.Fatalf("changing only the legal name beside an over-long display name: %v", err)
	}
	for name, args := range map[string][2]string{"legal": {long + "x", "Short"}, "display": {"Short", long + "x"}} {
		err := fresh().UpdateProfile(args[0], args[1], testNow)
		var he *humantext.Error
		if !errors.Is(err, tenant.ErrInvalid) || !errors.As(err, &he) || he.WireCode() != "too_long" {
			t.Errorf("a changed over-long %s name: err = %v, want too_long", name, err)
		}
	}
}

// rlo is U+202E (right-to-left override): it reorders the text around it.
var rlo = string(rune(0x202e))

var rloName = "Acme" + rlo + "Ltd"

func requireInvalidCharacters(t *testing.T, err error, field string) {
	t.Helper()
	var he *humantext.Error
	if !errors.Is(err, tenant.ErrInvalid) || !errors.As(err, &he) || he.Field != field {
		t.Fatalf("err = %v, want tenant.ErrInvalid + humantext.Error for %q", err, field)
	}
}

func TestNew_RefusesNamesWithDirectionOverrideOrControlCharacters(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, legal, display, field string }{
		{"display name", "Acme Pvt Ltd", rloName, "display_name"},
		{"legal name", rloName, "Acme", "legal_name"},
		{"control character", "Acme\x07Ltd", "Acme", "legal_name"},
		{"line feed", "Acme", "Acme\nLtd", "display_name"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := tenant.New(tenancy.ID("11111111-1111-1111-1111-111111111111"), mustSlug(t, "acme-pharma"), c.legal, c.display, mustEmail(t, "a@b.io"), testNow)
			requireInvalidCharacters(t, err, c.field)
		})
	}
}

func legacyTenant(t *testing.T) *tenant.Tenant {
	t.Helper()
	return tenant.UnmarshalFromDB(tenant.Snapshot{
		ID: tenancy.ID("11111111-1111-1111-1111-111111111111"), Slug: mustSlug(t, "acme-pharma"),
		LegalName: rloName, DisplayName: rloName, Status: tenant.StatusActive, CreatedAt: testNow,
	})
}

func TestUpdateProfile_RefusesAChangedNameButAcceptsAnUnchangedLegacyOne(t *testing.T) {
	t.Parallel()
	tn := legacyTenant(t)

	// A full replace that re-sends the stored (legacy) values changes nothing and is accepted.
	if err := tn.UpdateProfile(rloName, rloName, testNow); err != nil {
		t.Fatalf("unchanged legacy values must be accepted: %v", err)
	}
	// Changing one field to another bad value is refused, naming that field.
	requireInvalidCharacters(t, tn.UpdateProfile(rloName, rloName+"x", testNow), "display_name")
	requireInvalidCharacters(t, tn.UpdateProfile(rloName+"x", rloName, testNow), "legal_name")
	if tn.DisplayName() != rloName || tn.LegalName() != rloName {
		t.Fatal("a refused update must change nothing")
	}
	// Fixing one field while re-sending the other legacy value is accepted.
	if err := tn.UpdateProfile("Acme Pvt Ltd", rloName, testNow); err != nil {
		t.Fatalf("fixing one field: %v", err)
	}
}

func TestSuspend_RefuseReasonsWithControlCharacters(t *testing.T) {
	t.Parallel()
	active := func() *tenant.Tenant {
		return tenant.UnmarshalFromDB(tenant.Snapshot{ID: tenancy.ID("11111111-1111-1111-1111-111111111111"),
			Slug: mustSlug(t, "acme-pharma"), LegalName: "Acme", DisplayName: "Acme", Status: tenant.StatusActive, CreatedAt: testNow})
	}
	requireInvalidCharacters(t, active().Suspend("unpaid"+rlo+"invoice", testNow), "reason")
}

// C5-1: a section edit that changes something moves the tenant's version by one; an edit that changes
// nothing leaves it, so a re-sent unchanged form never makes a colleague's copy stale.
func TestTenantVersion_MovesOnlyWithARealSectionChange(t *testing.T) {
	t.Parallel()
	tn := newPendingTenant(t)
	require.EqualValues(t, 0, tn.Version(), "never changed")

	require.NoError(t, tn.UpdateProfile("New Acme Pharma Pvt Ltd", "Acme New", testNow))
	require.EqualValues(t, 1, tn.Version())

	require.NoError(t, tn.UpdateProfile("New Acme Pharma Pvt Ltd", "Acme New", testNow))
	require.EqualValues(t, 1, tn.Version(), "the same names again change nothing")

	require.NoError(t, tn.UpdateProfile("Newer Acme Pharma Pvt Ltd", "Acme New", testNow))
	require.EqualValues(t, 2, tn.Version())
}
