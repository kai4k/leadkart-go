//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Re-review 2 RR2-C1: accounts are admin-managed, so whenever a person regains access to a
// company the credential is freshly issued by the admin side. Reactivation, the one way back to
// a company the person was in before, issues a fresh temporary password like a reset.

// The reviewer's scenario. B adds P and deactivates them; C adds P, resets P's password, P signs
// in with it and changes it to Z, and C deactivates P. B reactivates P: the answer is a fresh
// temporary password (201, no-store); Z, C's temporary password and C's initial password are
// refused alike, P's session ends, and only the reactivation's password signs in (must change).
func TestE2E_AccountRecovery_ReactivationIssuesAFreshTemporaryPassword(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	b := f.registerAndLogin(t, "rr2react")
	c := f.registerAndLogin(t, "rr2other")
	deactivate := func(token, membershipID string) {
		t.Helper()
		f.wantStatus(t, "deactivate", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+membershipID+"/departures", token,
			ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)
	}
	p := f.createMember(t, b, "returner")
	deactivate(b.AccessToken, p.membershipID)

	cInitial := "Joining-Pass-2026!" + ids.NewV7().String()[24:]
	joined := f.authedJSON(t, http.MethodPost, "/api/v1/users", c.AccessToken,
		ports.CreateUserRequest{Email: p.email, Password: cInitial, FirstName: "Returning", LastName: "Member"})
	f.wantStatus(t, "C adds P", joined, http.StatusCreated)
	atC := decodeInto[ports.CreateUserResponse](t, joined.body).MembershipID
	reset := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+atC+"/password-resets", c.AccessToken, nil)
	f.wantStatus(t, "C resets P", reset, http.StatusCreated)
	cTemp := decodeInto[ports.TemporaryPasswordResponse](t, reset.body).TemporaryPassword
	z := "Chosen-At-C-2026!" + ids.NewV7().String()[24:]
	f.wantStatus(t, "P changes C's temporary password to Z", f.authedJSON(t, http.MethodPost, "/api/v1/auth/change-password",
		f.rawLogin(t, p.email, cTemp).AccessToken, ports.ChangePasswordRequest{CurrentPassword: cTemp, NewPassword: z}), http.StatusNoContent)
	session := f.rawLogin(t, p.email, z)
	deactivate(c.AccessToken, atC)

	r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+p.membershipID+"/reactivate", b.AccessToken, nil)
	f.wantStatus(t, "B reactivates P", r, http.StatusCreated)
	if cc := r.header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q, want no-store", cc)
	}
	got := decodeInto[ports.ReactivateUserResponse](t, r.body)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("temporary password: %d characters, want one", len(got.TemporaryPassword))
	}
	f.wantSignInRefused(t, "Z, the password P chose at C", p.email, z)
	f.wantSignInRefused(t, "C's temporary password", p.email, cTemp)
	f.wantSignInRefused(t, "C's initial password", p.email, cInitial)
	f.wantSignInRefused(t, "B's initial password", p.email, p.password)
	if s := f.refreshStatus(t, session.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("P's session from before the reactivation refreshes: %d, want 401", s)
	}
	f.wantMustChange(t, "the reactivation's temporary password", p.email, got.TemporaryPassword)
	// Re-review 3 N4: the reactivation's audit names the admin who issued the password (the last
	// initial password issued to P; C's join issued the one before).
	if issuers := initialPasswordIssuers(t, f, p.personID); len(issuers) == 0 || issuers[len(issuers)-1] != b.PersonID {
		t.Fatalf("issued_by of P's initial passwords: %v, want the last to be B's owner %s", issuers, b.PersonID)
	}

	// A reactivation is never a silent no-op: an active member is refused, nothing issued.
	again := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+p.membershipID+"/reactivate", b.AccessToken, nil)
	f.wantForbidden(t, "reactivating an active member", again, http.StatusConflict, ports.ErrCodeUserAlreadyActive)
	f.wantMustChange(t, "the reactivation's temporary password after the refused one", p.email, got.TemporaryPassword)
}

// ADR 0079 amendment (2026-12-09, a login is (company, email)): the reviewer's scenario with P
// still Active at C. B's reactivation issues B's login a temporary password, as for anyone; C's
// login is another login and is untouched: Z still signs in, straight to C (it proves C only),
// P's session at C lives on, and B's temporary password signs in to B and must be changed.
func TestE2E_AccountRecovery_ReactivationOfAPersonActiveElsewhereLeavesTheirOtherLogin(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	b := f.registerAndLogin(t, "rr2keepb")
	c := f.registerAndLogin(t, "rr2keepc")
	p := f.createMember(t, b, "returner")
	f.wantStatus(t, "B marks P as left", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+p.membershipID+"/departures", b.AccessToken,
		ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)
	cInitial := "Joining-Pass-2026!" + ids.NewV7().String()[24:]
	f.wantStatus(t, "C adds P", f.authedJSON(t, http.MethodPost, "/api/v1/users", c.AccessToken,
		ports.CreateUserRequest{Email: p.email, Password: cInitial, FirstName: "Returning", LastName: "Member"}), http.StatusCreated)
	z := "Chosen-At-C-2026!" + ids.NewV7().String()[24:]
	f.wantStatus(t, "P changes C's initial password to Z", f.authedJSON(t, http.MethodPost, "/api/v1/auth/change-password",
		f.rawLogin(t, p.email, cInitial).AccessToken, ports.ChangePasswordRequest{CurrentPassword: cInitial, NewPassword: z}), http.StatusNoContent)
	session := f.rawLogin(t, p.email, z)
	issuedBefore := len(initialPasswordIssuers(t, f, p.personID))

	r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+p.membershipID+"/reactivate", b.AccessToken, nil)
	f.wantStatus(t, "B reactivates P", r, http.StatusCreated)
	got := decodeInto[ports.ReactivateUserResponse](t, r.body)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("reactivation of a person active at C: temporary password of %d characters, want one", len(got.TemporaryPassword))
	}
	if s := f.refreshStatus(t, session.RefreshToken); s != http.StatusOK {
		t.Fatalf("P's session at C after B's reactivation refreshes: %d, want 200", s)
	}
	if atC := f.rawLogin(t, p.email, z); atC.MustChangePassword || tenantOfToken(t, atC.AccessToken) != c.TenantID {
		t.Fatalf("Z after the reactivation: tenant %s, must change %v; want C's session, no change asked", tenantOfToken(t, atC.AccessToken), atC.MustChangePassword)
	}
	if atB := f.rawLogin(t, p.email, got.TemporaryPassword); !atB.MustChangePassword || tenantOfToken(t, atB.AccessToken) != b.TenantID {
		t.Fatalf("B's temporary password: tenant %s, must change %v; want B's session, change asked", tenantOfToken(t, atB.AccessToken), atB.MustChangePassword)
	}
	if n := len(initialPasswordIssuers(t, f, p.personID)); n != issuedBefore+1 {
		t.Fatalf("%d initial passwords issued to P by the reactivation, want one", n-issuedBefore)
	}
}

// Reactivation is decided like a reset: an owner's is LeadKart staff's (through an operator
// scope, the reset budget's acting person the operator), and a member below the Administrator
// tier holding identity.users.reactivate is refused.
func TestE2E_AccountRecovery_WhoMayReactivate(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "rr2who")
	second := f.addSecondOwner(t, owner, "rr2-owner2")
	f.wantStatus(t, "the owner deactivates the second owner", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+second.membershipID+"/departures",
		owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)

	f.wantForbidden(t, "an owner reactivating an owner", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+second.membershipID+"/reactivate",
		owner.AccessToken, nil), http.StatusForbidden, ports.ErrCodeStaffAuthorityRequired)

	f.wantMustChange(t, "the owner's fresh temporary password", second.email, f.staffReactivate(t, owner.TenantID, second.membershipID))
	f.wantSignInRefused(t, "the owner's password from before", second.email, second.password)
	if u := f.getUser(t, owner.AccessToken, second.membershipID); u.Status != "active" {
		t.Fatalf("the owner after the staff reactivation: %q, want active", u.Status)
	}
}

// Re-review 2 OOS-A: adding a former member of the company again is a 409 that names the way
// back (reactivation), never a 500 from the one-membership-per-company index; nothing changes.
func TestE2E_AccountRecovery_AFormerMemberIsReactivatedNotAddedAgain(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "rr2again")
	m := f.createMember(t, owner, "former")
	f.wantStatus(t, "deactivate", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)

	again := f.authedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken,
		ports.CreateUserRequest{Email: m.email, Password: "Again-Pass-2026!" + ids.NewV7().String()[24:], FirstName: "Former", LastName: "Member"})
	f.wantForbidden(t, "adding a former member again", again, http.StatusConflict, ports.ErrCodeUserAlreadyMember)
	if u := f.getUser(t, owner.AccessToken, m.membershipID); u.Status != "left" {
		t.Fatalf("the refused add left the former member %q, want left", u.Status)
	}
	f.wantSignInRefused(t, "the former member", m.email, m.password)
}

// Re-review 3 N4: the registration route names the operator behind it, so the audit of a
// returning owner's replaced credential (identity.person_initial_password_issued.v1) carries the
// operator's person as issued_by, end to end.
func TestE2E_AccountRecovery_ARegistrationForAReturningOwnerNamesTheOperator(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	a := f.registerAndLogin(t, "rr3reg")
	returning := f.createMember(t, a, "returning")
	f.wantStatus(t, "deactivate", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+returning.membershipID+"/departures", a.AccessToken,
		ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)

	operatorID := ids.NewV7().String()
	op := mintOperatorJWT(t, f, operatorID, []string{permission.IdentityPermissions.Platform.TenantsCreate}, true)
	// Company a issued the returning person's first login when it added them (every join issues
	// one, ADR 0079 amendment of 2026-12-09): its issuer is a's owner.
	if got := initialPasswordIssuers(t, f, returning.personID); len(got) != 1 || got[0] != a.PersonID {
		t.Fatalf("issued_by of company a's login: %v, want a's owner %s", got, a.PersonID)
	}
	suffix := ids.NewV7().String()[24:]
	reg := f.authedJSON(t, http.MethodPost, "/api/v1/tenants", op, ports.RegisterTenantRequest{
		Slug: "rr3-returning-" + suffix, LegalName: "Returning Owner Pharma Pvt Ltd", DisplayName: "Returning Owner",
		AdminEmail: returning.email, AdminPassword: "Owner-Again-2026!" + suffix, AdminFirstName: "Returning", AdminLastName: "Owner",
	})
	f.wantStatus(t, "register a company for the returning owner", reg, http.StatusCreated)
	if got := initialPasswordIssuers(t, f, returning.personID); len(got) != 2 || got[1] != operatorID {
		t.Fatalf("issued_by of the returning owner's initial passwords: %v, want a's owner then exactly the operator %s", got, operatorID)
	}
}

// initialPasswordIssuers lists issued_by of every identity.person_initial_password_issued.v1 the
// outbox holds for the person (empty when no person was behind the call).
func initialPasswordIssuers(t *testing.T, f e2eFixture, personID string) []string {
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

// staffReactivate reactivates a member through a LeadKart operator's scope on the company (an
// owner's reactivation is staff's) and answers the fresh temporary password.
func (f e2eFixture) staffReactivate(t *testing.T, tenantID, membershipID string) string {
	t.Helper()
	r := f.staffReactivation(t, tenantID, membershipID)
	f.wantStatus(t, "staff reactivate "+membershipID, r, http.StatusCreated)
	return decodeInto[ports.ReactivateUserResponse](t, r.body).TemporaryPassword
}

// staffReactivation is staffReactivate's request, answered as it is.
func (f e2eFixture) staffReactivation(t *testing.T, tenantID, membershipID string) httpResp {
	t.Helper()
	return f.doWithHeaders(t, http.MethodPost, "/api/v1/users/"+membershipID+"/reactivate", f.staffOperator(t), nil, scopeHdr(tenantID))
}

// staffOperator mints a LeadKart operator who may reactivate any member of a company in scope, an
// owner included. Each is a fresh acting person, so a test of many rounds never spends one budget.
func (f e2eFixture) staffOperator(t *testing.T) string {
	t.Helper()
	p := permission.IdentityPermissions
	return mintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.TenantsOwnership}, false)
}

// signInAfterReactivation signs a reactivated member in with the temporary password they were
// given (must-change cleared, as loginToken does), past the stamp the reactivation rotated.
func (f e2eFixture) signInAfterReactivation(t *testing.T, personID, addr, temp string) string {
	t.Helper()
	f.evictStamp(t, personID)
	return f.loginToken(t, addr, temp)
}
