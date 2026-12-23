//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Re-review 2 RR2-C1: accounts are admin-managed, so whenever a person regains access to a
// company the credential is freshly issued by the admin side. Reactivation, the one way back to
// a company the person was in before, issues a fresh temporary password like a reset.

// The reviewer's scenario. B adds P and deactivates them; C adds P, resets P's password, P signs
// in with it and changes it to Z, and C deactivates P. B reactivates P: the answer is a fresh
// temporary password (201, no-store); Z, C's temporary password and C's initial password are
// refused alike, P's session ends, and only the reactivation's password signs in (must change).
func TestHTTP_AccountRecovery_ReactivationIssuesAFreshTemporaryPassword(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "rr2react")
	c := f.RegisterAndLogin(t, "rr2other")
	deactivate := func(token, membershipID string) {
		t.Helper()
		f.WantStatus(t, "deactivate", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+membershipID+"/departures", token,
			ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)
	}
	p := f.CreateMember(t, b, "returner")
	deactivate(b.AccessToken, p.MembershipID)

	cInitial := "Joining-Pass-2026!" + ids.NewV7().String()[24:]
	joined := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", c.AccessToken,
		ports.CreateUserRequest{Email: p.Email, Password: cInitial, FirstName: "Returning", LastName: "Member"})
	f.WantStatus(t, "C adds P", joined, http.StatusCreated)
	atC := hosttest.DecodeInto[ports.CreateUserResponse](t, joined.Body).MembershipID
	reset := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+atC+"/password-resets", c.AccessToken, nil)
	f.WantStatus(t, "C resets P", reset, http.StatusCreated)
	cTemp := hosttest.DecodeInto[ports.TemporaryPasswordResponse](t, reset.Body).TemporaryPassword
	z := "Chosen-At-C-2026!" + ids.NewV7().String()[24:]
	f.WantStatus(t, "P changes C's temporary password to Z", f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password",
		f.RawLogin(t, p.Email, cTemp).AccessToken, ports.ChangePasswordRequest{CurrentPassword: cTemp, NewPassword: z}), http.StatusNoContent)
	session := f.RawLogin(t, p.Email, z)
	deactivate(c.AccessToken, atC)

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+p.MembershipID+"/reactivate", b.AccessToken, nil)
	f.WantStatus(t, "B reactivates P", r, http.StatusCreated)
	if cc := r.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q, want no-store", cc)
	}
	got := hosttest.DecodeInto[ports.ReactivateUserResponse](t, r.Body)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("temporary password: %d characters, want one", len(got.TemporaryPassword))
	}
	f.WantSignInRefused(t, "Z, the password P chose at C", p.Email, z)
	f.WantSignInRefused(t, "C's temporary password", p.Email, cTemp)
	f.WantSignInRefused(t, "C's initial password", p.Email, cInitial)
	f.WantSignInRefused(t, "B's initial password", p.Email, p.Password)
	if s := f.RefreshStatus(t, session.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("P's session from before the reactivation refreshes: %d, want 401", s)
	}
	f.WantMustChange(t, "the reactivation's temporary password", p.Email, got.TemporaryPassword)
	// Re-review 3 N4: the reactivation's audit names the admin who issued the password (the last
	// initial password issued to P; C's join issued the one before).
	if issuers := initialPasswordIssuers(t, f, p.PersonID); len(issuers) == 0 || issuers[len(issuers)-1] != b.PersonID {
		t.Fatalf("issued_by of P's initial passwords: %v, want the last to be B's owner %s", issuers, b.PersonID)
	}

	// A reactivation is never a silent no-op: an active member is refused, nothing issued.
	again := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+p.MembershipID+"/reactivate", b.AccessToken, nil)
	f.WantForbidden(t, "reactivating an active member", again, http.StatusConflict, ports.ErrCodeUserAlreadyActive)
	f.WantMustChange(t, "the reactivation's temporary password after the refused one", p.Email, got.TemporaryPassword)
}

// ADR 0079 amendment (2026-12-09, a login is (company, email)): the reviewer's scenario with P
// still Active at C. B's reactivation issues B's login a temporary password, as for anyone; C's
// login is another login and is untouched: Z still signs in, straight to C (it proves C only),
// P's session at C lives on, and B's temporary password signs in to B and must be changed.
func TestHTTP_AccountRecovery_ReactivationOfAPersonActiveElsewhereLeavesTheirOtherLogin(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "rr2keepb")
	c := f.RegisterAndLogin(t, "rr2keepc")
	p := f.CreateMember(t, b, "returner")
	f.WantStatus(t, "B marks P as left", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+p.MembershipID+"/departures", b.AccessToken,
		ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)
	cInitial := "Joining-Pass-2026!" + ids.NewV7().String()[24:]
	f.WantStatus(t, "C adds P", f.AuthedJSON(t, http.MethodPost, "/api/v1/users", c.AccessToken,
		ports.CreateUserRequest{Email: p.Email, Password: cInitial, FirstName: "Returning", LastName: "Member"}), http.StatusCreated)
	z := "Chosen-At-C-2026!" + ids.NewV7().String()[24:]
	f.WantStatus(t, "P changes C's initial password to Z", f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password",
		f.RawLogin(t, p.Email, cInitial).AccessToken, ports.ChangePasswordRequest{CurrentPassword: cInitial, NewPassword: z}), http.StatusNoContent)
	session := f.RawLogin(t, p.Email, z)
	issuedBefore := len(initialPasswordIssuers(t, f, p.PersonID))

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+p.MembershipID+"/reactivate", b.AccessToken, nil)
	f.WantStatus(t, "B reactivates P", r, http.StatusCreated)
	got := hosttest.DecodeInto[ports.ReactivateUserResponse](t, r.Body)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("reactivation of a person active at C: temporary password of %d characters, want one", len(got.TemporaryPassword))
	}
	if s := f.RefreshStatus(t, session.RefreshToken); s != http.StatusOK {
		t.Fatalf("P's session at C after B's reactivation refreshes: %d, want 200", s)
	}
	if atC := f.RawLogin(t, p.Email, z); atC.MustChangePassword || hosttest.TenantOfToken(t, atC.AccessToken) != c.TenantID {
		t.Fatalf("Z after the reactivation: tenant %s, must change %v; want C's session, no change asked", hosttest.TenantOfToken(t, atC.AccessToken), atC.MustChangePassword)
	}
	if atB := f.RawLogin(t, p.Email, got.TemporaryPassword); !atB.MustChangePassword || hosttest.TenantOfToken(t, atB.AccessToken) != b.TenantID {
		t.Fatalf("B's temporary password: tenant %s, must change %v; want B's session, change asked", hosttest.TenantOfToken(t, atB.AccessToken), atB.MustChangePassword)
	}
	if n := len(initialPasswordIssuers(t, f, p.PersonID)); n != issuedBefore+1 {
		t.Fatalf("%d initial passwords issued to P by the reactivation, want one", n-issuedBefore)
	}
}

// Reactivation is decided like a reset: an owner's is LeadKart staff's (through an operator
// scope, the reset budget's acting person the operator), and a member below the Administrator
// tier holding identity.users.reactivate is refused.
func TestHTTP_AccountRecovery_WhoMayReactivate(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rr2who")
	second := f.AddSecondOwner(t, owner, "rr2-owner2")
	f.WantStatus(t, "the owner deactivates the second owner", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+second.MembershipID+"/departures",
		owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)

	f.WantForbidden(t, "an owner reactivating an owner", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+second.MembershipID+"/reactivate",
		owner.AccessToken, nil), http.StatusForbidden, ports.ErrCodeStaffAuthorityRequired)

	f.WantMustChange(t, "the owner's fresh temporary password", second.Email, f.StaffReactivate(t, owner.TenantID, second.MembershipID))
	f.WantSignInRefused(t, "the owner's password from before", second.Email, second.Password)
	if u := f.GetUser(t, owner.AccessToken, second.MembershipID); u.Status != "active" {
		t.Fatalf("the owner after the staff reactivation: %q, want active", u.Status)
	}
}

// Re-review 2 OOS-A: adding a former member of the company again is a 409 that names the way
// back (reactivation), never a 500 from the one-membership-per-company index; nothing changes.
func TestHTTP_AccountRecovery_AFormerMemberIsReactivatedNotAddedAgain(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "rr2again")
	m := f.CreateMember(t, owner, "former")
	f.WantStatus(t, "deactivate", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)

	again := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken,
		ports.CreateUserRequest{Email: m.Email, Password: "Again-Pass-2026!" + ids.NewV7().String()[24:], FirstName: "Former", LastName: "Member"})
	f.WantForbidden(t, "adding a former member again", again, http.StatusConflict, ports.ErrCodeUserAlreadyMember)
	if u := f.GetUser(t, owner.AccessToken, m.MembershipID); u.Status != "left" {
		t.Fatalf("the refused add left the former member %q, want left", u.Status)
	}
	f.WantSignInRefused(t, "the former member", m.Email, m.Password)
}

// Re-review 3 N4: the registration route names the operator behind it, so the audit of a
// returning owner's replaced credential (identity.person_initial_password_issued.v1) carries the
// operator's person as issued_by, end to end.
func TestHTTP_AccountRecovery_ARegistrationForAReturningOwnerNamesTheOperator(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "rr3reg")
	returning := f.CreateMember(t, a, "returning")
	f.WantStatus(t, "deactivate", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+returning.MembershipID+"/departures", a.AccessToken,
		ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)

	operatorID := ids.NewV7().String()
	op := hosttest.MintOperatorJWT(t, f, operatorID, []string{permission.IdentityPermissions.Platform.TenantsCreate}, true)
	// Company a issued the returning person's first login when it added them (every join issues
	// one, ADR 0079 amendment of 2026-12-09): its issuer is a's owner.
	if got := initialPasswordIssuers(t, f, returning.PersonID); len(got) != 1 || got[0] != a.PersonID {
		t.Fatalf("issued_by of company a's login: %v, want a's owner %s", got, a.PersonID)
	}
	suffix := ids.NewV7().String()[24:]
	reg := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants", op, ports.RegisterTenantRequest{
		Slug: "rr3-returning-" + suffix, LegalName: "Returning Owner Pharma Pvt Ltd", DisplayName: "Returning Owner",
		AdminEmail: returning.Email, AdminPassword: "Owner-Again-2026!" + suffix, AdminFirstName: "Returning", AdminLastName: "Owner",
	})
	f.WantStatus(t, "register a company for the returning owner", reg, http.StatusCreated)
	if got := initialPasswordIssuers(t, f, returning.PersonID); len(got) != 2 || got[1] != operatorID {
		t.Fatalf("issued_by of the returning owner's initial passwords: %v, want a's owner then exactly the operator %s", got, operatorID)
	}
}

// initialPasswordIssuers lists issued_by of every identity.person_initial_password_issued.v1 the
// outbox holds for the person (empty when no person was behind the call).
func initialPasswordIssuers(t *testing.T, f hosttest.HTTPFixture, personID string) []string {
	t.Helper()
	var out []string
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, f.Pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != "identity.person_initial_password_issued.v1" {
			continue
		}
		var e struct {
			PersonID string `json:"person_id"`
			IssuedBy string `json:"issued_by"`
		}
		if err := json.Unmarshal(row.Message.Payload, &e); err != nil {
			t.Fatalf("decode the initial-password event: %v", err)
		}
		if e.PersonID == personID {
			out = append(out, e.IssuedBy)
		}
	}
	return out
}
