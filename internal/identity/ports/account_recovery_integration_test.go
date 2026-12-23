//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres; no time-dependent logic.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0078: LeadKart sends no email. These prove the admin-managed sign-in over the real
// wiring: the reset's temporary password shown once, the email edit, and the request
// workflow, each ending every session of the person.

func TestHTTP_AccountRecovery_AdminResetShowsTheTemporaryPasswordOnceAndEndsEverySession(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "reset")
	m := f.CreateMember(t, owner, "forgot")
	before := f.LoginPair(t, m.Email, m.Password)

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/password-resets", owner.AccessToken, nil)
	f.WantStatus(t, "reset", r, http.StatusCreated)
	if cc := r.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q, want no-store", cc)
	}
	got := hosttest.DecodeInto[ports.TemporaryPasswordResponse](t, r.Body)
	if len(got.TemporaryPassword) < 16 || !got.MustChangePassword {
		t.Fatalf("temporary password: %d characters, must_change %v", len(got.TemporaryPassword), got.MustChangePassword)
	}

	// Every session ended; the old password no longer signs in; the temporary one does, flagged.
	if s := f.RefreshStatus(t, before.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("refresh after the reset: %d, want 401", s)
	}
	if s := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: m.Password, DeviceLabel: "old"}).Status; s != http.StatusUnauthorized {
		t.Fatalf("old password: %d, want 401", s)
	}
	if lr := f.RawLogin(t, m.Email, got.TemporaryPassword); !lr.MustChangePassword {
		t.Fatal("the temporary password must be changed at the next sign-in")
	}

	// X-Command-Id never replays the answer: a second reset is a new password.
	again := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/password-resets", owner.AccessToken, nil,
		map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-00000000c0de"})
	f.WantStatus(t, "second reset", again, http.StatusCreated)
	if hosttest.DecodeInto[ports.TemporaryPasswordResponse](t, again.Body).TemporaryPassword == got.TemporaryPassword {
		t.Fatal("a second reset answered the same temporary password")
	}
}

func TestHTTP_AccountRecovery_WhoMayResetAPassword(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "resetwho")
	m := f.CreateMember(t, owner, "rep")
	repTok := f.LoginToken(t, m.Email, m.Password)
	path := func(id string) string { return "/api/v1/users/" + id + "/password-resets" }

	f.WantForbidden(t, "a rep without identity.users.update", f.AuthedJSON(t, http.MethodPost, path(owner.MembershipID), repTok, nil),
		http.StatusForbidden, ports.ErrCodeForbidden)
	f.WantForbidden(t, "the owner on themself", f.AuthedJSON(t, http.MethodPost, path(owner.MembershipID), owner.AccessToken, nil),
		http.StatusForbidden, ports.ErrCodeSelfModificationForbidden)

	// An owner's sign-in is LeadKart staff's: the platform route resets it.
	op := f.MintPlatformToken(t, "")
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+owner.PersonID+"/password-resets", op, nil)
	f.WantStatus(t, "staff reset of the owner", r, http.StatusCreated)
	if s := f.RefreshStatus(t, owner.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("owner refresh after the staff reset: %d, want 401", s)
	}
}

func TestHTTP_AccountRecovery_AdminEditsAMembersEmail(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "emailedit")
	m := f.CreateMember(t, owner, "moved")
	other := f.CreateMember(t, owner, "taken")
	before := f.LoginPair(t, m.Email, m.Password)
	path := "/api/v1/users/" + m.MembershipID + "/email"

	f.WantForbidden(t, "an address in use", f.AuthedJSON(t, http.MethodPut, path, owner.AccessToken, ports.ChangeUserEmailRequest{Email: other.Email}),
		http.StatusConflict, ports.ErrCodeEmailTaken)
	f.WantForbidden(t, "the same address", f.AuthedJSON(t, http.MethodPut, path, owner.AccessToken, ports.ChangeUserEmailRequest{Email: m.Email}),
		http.StatusUnprocessableEntity, ports.ErrCodeEmailSame)

	newAddr := "moved-new-" + m.MembershipID[len(m.MembershipID)-8:] + "@http.test"
	r := f.AuthedJSON(t, http.MethodPut, path, owner.AccessToken, ports.ChangeUserEmailRequest{Email: newAddr})
	f.WantStatus(t, "edit", r, http.StatusOK)
	if u := hosttest.DecodeInto[ports.UserDto](t, r.Body); u.Email != newAddr {
		t.Fatalf("answered email %q, want %q", u.Email, newAddr)
	}
	if s := f.RefreshStatus(t, before.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("refresh after the email edit: %d, want 401", s)
	}
	f.LoginToken(t, newAddr, m.Password) // signs in with the new address
}

func TestHTTP_AccountRecovery_EmailChangeRequestWorkflow(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "ecr")
	m := f.CreateMember(t, owner, "asker")
	repTok := f.LoginToken(t, m.Email, m.Password)
	newAddr := "asker-new-" + m.MembershipID[len(m.MembershipID)-8:] + "@http.test"

	// The member asks; it is the company's to decide.
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", repTok,
		ports.CreateEmailChangeRequestRequest{NewEmail: newAddr, Reason: "My work address changed"})
	f.WantStatus(t, "create", r, http.StatusCreated)
	req := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body)
	if req.State != "pending" || req.Approver != "company" || req.NewEmail != newAddr || req.CurrentEmail != m.Email {
		t.Fatalf("created %+v", req)
	}

	// Nobody decides their own; the member sees their own; the owner's queue holds it.
	f.WantForbidden(t, "self approve", f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", repTok, nil),
		http.StatusForbidden, ports.ErrCodeSelfModificationForbidden)
	mine := hosttest.DecodeInto[ports.ListEmailChangeRequestsResponse](t, f.AuthedJSON(t, http.MethodGet, "/api/v1/email-change-requests", repTok, nil).Body)
	if len(mine.Requests) != 1 || mine.Requests[0].ID != req.ID {
		t.Fatalf("the requester's list: %+v", mine)
	}
	queue := hosttest.DecodeInto[ports.ListEmailChangeRequestsResponse](t,
		f.AuthedJSON(t, http.MethodGet, "/api/v1/email-change-requests?role=approver", owner.AccessToken, nil).Body)
	if len(queue.Requests) != 1 || queue.Requests[0].ID != req.ID {
		t.Fatalf("the owner's queue: %+v", queue)
	}

	// A deny needs its reason.
	f.WantStatus(t, "deny without a body", f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/deny", owner.AccessToken, nil),
		http.StatusBadRequest)

	// The owner approves: the email changes and the member signs in with it.
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", owner.AccessToken, nil)
	f.WantStatus(t, "approve", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body); got.State != "approved" || got.DecidedByMembershipID != owner.MembershipID {
		t.Fatalf("approved %+v", got)
	}
	f.WantForbidden(t, "a second decision", f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", owner.AccessToken, nil),
		http.StatusConflict, ports.ErrCodeEmailChangeRequestNotPending)
	f.LoginToken(t, newAddr, m.Password)
}

func TestHTTP_AccountRecovery_AnOwnersRequestIsStaffs(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "ecrown")
	newAddr := "owner-new-" + owner.MembershipID[len(owner.MembershipID)-8:] + "@http.test"

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", owner.AccessToken,
		ports.CreateEmailChangeRequestRequest{NewEmail: newAddr, Reason: "New domain"})
	f.WantStatus(t, "create", r, http.StatusCreated)
	req := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body)
	if req.Approver != "platform" {
		t.Fatalf("an owner's request approver %q, want platform", req.Approver)
	}

	op := f.MintPlatformToken(t, "")
	queue := hosttest.DecodeInto[ports.ListEmailChangeRequestsResponse](t, f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/email-change-requests", op, nil).Body)
	found := false
	for _, q := range queue.Requests {
		found = found || q.ID == req.ID
	}
	if !found {
		t.Fatalf("the staff queue misses the owner's request: %+v", queue)
	}
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/email-change-requests/"+req.ID+"/deny", op,
		ports.DenyEmailChangeRequestRequest{DecisionReason: "Ask from the company domain"})
	f.WantStatus(t, "staff deny", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body); got.State != "denied" || !got.DecidedByStaff || got.DecisionReason != "Ask from the company domain" {
		t.Fatalf("denied %+v", got)
	}

	// The requester withdraws a new one.
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", owner.AccessToken,
		ports.CreateEmailChangeRequestRequest{NewEmail: newAddr, Reason: "Again"})
	f.WantStatus(t, "second create", r, http.StatusCreated)
	second := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body)
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+second.ID+"/cancel", owner.AccessToken, nil)
	f.WantStatus(t, "cancel", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body); got.State != "cancelled" || got.CancelCause != "withdrawn" {
		t.Fatalf("cancelled %+v", got)
	}
}
