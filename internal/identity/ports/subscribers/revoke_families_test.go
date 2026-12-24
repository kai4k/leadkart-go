package subscribers_test

import (
	"bytes"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
)

var tenantCascadeNow = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

func seedTenantFamily(t *testing.T, repo *refreshtokentest.FakeRepository, tid tenancy.ID, n int) *refreshtoken.Family {
	t.Helper()
	hash, err := refreshtoken.NewTokenHash(strings.Repeat("a", 60) + leftPad4(n))
	if err != nil {
		t.Fatal(err)
	}
	f, err := refreshtoken.NewFamily(
		refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()), person.ID(ids.NewV7().String()), tid,
		"device", hash, time.Hour, tenantCascadeNow.Add(time.Duration(n)*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Add(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	return f
}

func leftPad4(n int) string {
	s := strconv.Itoa(n)
	return strings.Repeat("0", 4-len(s)) + s
}

// A tenant suspension ends every active family of that tenant (more than one page of
// them), leaves the other tenants' families alone, and is idempotent on redelivery.
func TestRevokeFamilies_TenantSuspended_RevokesEveryActiveFamilyOfThatTenantOnly(t *testing.T) {
	t.Parallel()
	repo := refreshtokentest.NewFakeRepository()
	suspended := tenancy.ID(uuid.NewString())
	other := tenancy.ID(uuid.NewString())

	const mine = 1001 // two pages of 500 and a remainder
	for i := range mine {
		seedTenantFamily(t, repo, suspended, i)
	}
	survivor := seedTenantFamily(t, repo, other, mine+1)

	h := subscribers.NewRevokeFamiliesOnSecurityChange(repo, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return tenantCascadeNow })
	evt := &integrationevents.TenantSuspendedV1{TenantID: uuid.MustParse(suspended.String()), Reason: "payment overdue", OccurredAtUTC: tenantCascadeNow}
	if err := h.HandleTenantSuspended(t.Context(), evt); err != nil {
		t.Fatalf("HandleTenantSuspended: %v", err)
	}

	left, err := repo.ListActiveForTenant(t.Context(), suspended, 5000)
	if err != nil || len(left) != 0 {
		t.Fatalf("%d active families left for the suspended tenant (%v), want 0", len(left), err)
	}
	if active, _ := repo.ListActiveForTenant(t.Context(), other, 10); len(active) != 1 || active[0].ID() != survivor.ID() {
		t.Fatalf("another tenant's family was touched: %d active", len(active))
	}
	some, _ := repo.GetByID(t.Context(), survivor.ID())
	if some.IsRevoked() {
		t.Fatal("survivor revoked")
	}

	// Redelivery (the outbox is at-least-once): a no-op, no error.
	if err := h.HandleTenantSuspended(t.Context(), evt); err != nil {
		t.Fatalf("redelivery: %v", err)
	}
}

func TestRevokeFamilies_TenantSuspended_RecordsTheReason(t *testing.T) {
	t.Parallel()
	repo := refreshtokentest.NewFakeRepository()
	tid := tenancy.ID(uuid.NewString())
	f := seedTenantFamily(t, repo, tid, 1)
	h := subscribers.NewRevokeFamiliesOnSecurityChange(repo, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return tenantCascadeNow })
	if err := h.HandleTenantSuspended(t.Context(), &integrationevents.TenantSuspendedV1{TenantID: uuid.MustParse(tid.String())}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.GetByID(t.Context(), f.ID())
	if err != nil || !got.IsRevoked() || got.RevokeReason() != "tenant_suspended" {
		t.Fatalf("revoked=%v reason=%q err=%v, want tenant_suspended", got.IsRevoked(), got.RevokeReason(), err)
	}
}

// seedPersonFamily stores an active family of person pid in tenant tid.
func seedPersonFamily(t *testing.T, repo *refreshtokentest.FakeRepository, pid person.ID, tid tenancy.ID, n int) *refreshtoken.Family {
	t.Helper()
	hash, err := refreshtoken.NewTokenHash(strings.Repeat("b", 60) + leftPad4(n))
	if err != nil {
		t.Fatal(err)
	}
	f, err := refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()), pid, tid, "device", hash, time.Hour, tenantCascadeNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Add(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	return f
}

// ADR 0079 (pre-flight F1): a person in companies A and B is switched off or marked as left in A;
// only A's families end, with the transition's own reason; B's session keeps working.
func TestRevokeFamilies_SwitchedOff_RevokesOnlyThatTenant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		reason string
		handle func(h *subscribers.RevokeFamiliesOnSecurityChange, pid, tid uuid.UUID) error
	}{
		{"membership_switched_off", func(h *subscribers.RevokeFamiliesOnSecurityChange, pid, tid uuid.UUID) error {
			return h.HandleMembershipSwitchedOff(t.Context(), &integrationevents.MembershipSwitchedOffV1{PersonID: pid, TenantIDClaim: tid})
		}},
		{"membership_left", func(h *subscribers.RevokeFamiliesOnSecurityChange, pid, tid uuid.UUID) error {
			return h.HandleMembershipLeft(t.Context(), &integrationevents.MembershipLeftV1{PersonID: pid, TenantIDClaim: tid})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			repo := refreshtokentest.NewFakeRepository()
			pid := person.ID(ids.NewV7().String())
			a, b := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
			inA := []*refreshtoken.Family{seedPersonFamily(t, repo, pid, a, 1), seedPersonFamily(t, repo, pid, a, 2)}
			inB := seedPersonFamily(t, repo, pid, b, 3)

			h := subscribers.NewRevokeFamiliesOnSecurityChange(repo, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return tenantCascadeNow })
			if err := tc.handle(h, uuid.MustParse(pid.String()), uuid.MustParse(a.String())); err != nil {
				t.Fatalf("handle: %v", err)
			}
			for _, f := range inA {
				got, err := repo.GetByID(t.Context(), f.ID())
				if err != nil || !got.IsRevoked() || got.RevokeReason() != tc.reason {
					t.Fatalf("company A family: revoked=%v reason=%q err=%v, want %s", got.IsRevoked(), got.RevokeReason(), err, tc.reason)
				}
			}
			if got, err := repo.GetByID(t.Context(), inB.ID()); err != nil || got.IsRevoked() {
				t.Fatalf("company B family was revoked (%v)", err)
			}
		})
	}
}

// A password change ends the sessions the old password opened: a session the person opened
// after the change (with the new password) outlives a late delivery of the change's event. The
// change itself ended the earlier ones in its own transaction; the event is the safety net.
func TestRevokeFamilies_PasswordChanged_SparesASessionOpenedAfterTheChange(t *testing.T) {
	t.Parallel()
	repo := refreshtokentest.NewFakeRepository()
	tid := tenancy.ID(uuid.NewString())
	before := seedTenantFamily(t, repo, tid, 0)
	pid := before.PersonID()
	hash, err := refreshtoken.NewTokenHash(strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	changedAt := tenantCascadeNow.Add(time.Second)
	after, err := refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()), pid, tid, "device", hash, time.Hour, changedAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Add(t.Context(), after); err != nil {
		t.Fatal(err)
	}
	h := subscribers.NewRevokeFamiliesOnSecurityChange(repo, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return changedAt.Add(time.Minute) })
	evt := &integrationevents.PersonPasswordChangedV1{PersonID: uuid.MustParse(pid.String()), TenantID: uuid.MustParse(tid.String()), OccurredAtUTC: changedAt}
	if err := h.HandlePasswordChanged(t.Context(), evt); err != nil {
		t.Fatal(err)
	}
	if f, _ := repo.GetByID(t.Context(), before.ID()); !f.IsRevoked() {
		t.Fatal("the session opened before the change survived it")
	}
	if f, _ := repo.GetByID(t.Context(), after.ID()); f.IsRevoked() {
		t.Fatal("the session opened with the new password was ended by the change's late event")
	}
}

// A global suspension, and an email or password change that names no company, end the person's
// sessions everywhere; an email change that names one ends them there only. Nobody else's end.
func TestRevokeFamilies_PersonChanges_EndTheRightSessions(t *testing.T) {
	t.Parallel()
	at := tenantCascadeNow.Add(time.Minute)
	type handler = subscribers.RevokeFamiliesOnSecurityChange
	for name, c := range map[string]struct {
		handle func(h *handler, pid, tid uuid.UUID) error
		reason string
		onlyA  bool
	}{
		"globally suspended": {func(h *handler, pid, _ uuid.UUID) error {
			return h.HandleGloballySuspended(t.Context(), &integrationevents.PersonGloballySuspendedV1{PersonID: pid})
		}, "globally_suspended", false},
		"email changed by staff": {func(h *handler, pid, _ uuid.UUID) error {
			return h.HandleEmailChanged(t.Context(), &integrationevents.PersonEmailChangedV1{PersonID: pid})
		}, "email_changed", false},
		"membership moved to another email": {func(h *handler, pid, tid uuid.UUID) error {
			return h.HandleEmailChanged(t.Context(), &integrationevents.PersonEmailChangedV1{PersonID: pid, TenantID: tid})
		}, "email_changed", true},
		"password changed, no company": {func(h *handler, pid, _ uuid.UUID) error {
			return h.HandlePasswordChanged(t.Context(), &integrationevents.PersonPasswordChangedV1{PersonID: pid, OccurredAtUTC: at})
		}, "password_changed", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := refreshtokentest.NewFakeRepository()
			pid := person.ID(ids.NewV7().String())
			a, b := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
			inA := []*refreshtoken.Family{seedPersonFamily(t, repo, pid, a, 1), seedPersonFamily(t, repo, pid, a, 2)}
			inB := seedPersonFamily(t, repo, pid, b, 3)
			stranger := seedPersonFamily(t, repo, person.ID(ids.NewV7().String()), a, 4)
			h := subscribers.NewRevokeFamiliesOnSecurityChange(repo, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return at })

			// Twice: the outbox delivers at least once.
			for range 2 {
				if err := c.handle(h, uuid.MustParse(pid.String()), uuid.MustParse(a.String())); err != nil {
					t.Fatalf("handle: %v", err)
				}
			}

			revoked := map[*refreshtoken.Family]bool{inA[0]: true, inA[1]: true, inB: !c.onlyA, stranger: false}
			for f, want := range revoked {
				got, err := repo.GetByID(t.Context(), f.ID())
				if err != nil {
					t.Fatal(err)
				}
				if got.IsRevoked() != want || (want && got.RevokeReason() != c.reason) {
					t.Errorf("family in %s of %s: revoked=%v reason=%q, want %v %s", f.TenantID(), f.PersonID(), got.IsRevoked(), got.RevokeReason(), want, c.reason)
				}
			}
		})
	}
}

// The SIEM subscriber warns for the two reuse reasons only.
func TestReuseDetectedSIEM_WarnsOnReuseOnly(t *testing.T) {
	t.Parallel()
	for reason, warns := range map[string]bool{
		"reuse_detected": true,
		refreshtoken.RevokeReasonReuseAfterExpiry: true,
		"logout": false,
		"":       false,
	} {
		var out bytes.Buffer
		h := subscribers.NewReuseDetectedSIEM(slog.New(slog.NewTextHandler(&out, nil)))
		if err := h.Handle(t.Context(), &integrationevents.RefreshTokenFamilyRevokedV1{Reason: reason}); err != nil {
			t.Fatalf("%q: %v", reason, err)
		}
		if got := strings.Contains(out.String(), "level=WARN"); got != warns {
			t.Errorf("reason %q: warned=%v, want %v (%s)", reason, got, warns, out.String())
		}
	}
}
