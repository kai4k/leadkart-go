//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres; no time-dependent logic.

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0078: LeadKart sends no email. These prove the admin-managed sign-in over the real
// wiring: the reset's temporary password shown once, the email edit, and the request
// workflow, each ending every session of the person.

func (f e2eFixture) wantStatus(t *testing.T, what string, r httpResp, status int) {
	t.Helper()
	if r.status != status {
		t.Fatalf("%s: %d %s, want %d", what, r.status, r.body, status)
	}
}

func (f e2eFixture) refreshStatus(t *testing.T, refreshToken string) int {
	t.Helper()
	return f.postJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: refreshToken}).status
}

func decodeInto[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %T: %v (%s)", out, err, body)
	}
	return out
}

func TestE2E_AccountRecovery_AdminResetShowsTheTemporaryPasswordOnceAndEndsEverySession(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "reset")
	m := f.createMember(t, owner, "forgot")
	before := f.loginPair(t, m.email, m.password)

	r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/password-resets", owner.AccessToken, nil)
	f.wantStatus(t, "reset", r, http.StatusCreated)
	if cc := r.header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q, want no-store", cc)
	}
	got := decodeInto[ports.TemporaryPasswordResponse](t, r.body)
	if len(got.TemporaryPassword) < 16 || !got.MustChangePassword {
		t.Fatalf("temporary password: %d characters, must_change %v", len(got.TemporaryPassword), got.MustChangePassword)
	}

	// Every session ended; the old password no longer signs in; the temporary one does, flagged.
	if s := f.refreshStatus(t, before.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("refresh after the reset: %d, want 401", s)
	}
	if s := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.email, Password: m.password, DeviceLabel: "old"}).status; s != http.StatusUnauthorized {
		t.Fatalf("old password: %d, want 401", s)
	}
	if lr := f.rawLogin(t, m.email, got.TemporaryPassword); !lr.MustChangePassword {
		t.Fatal("the temporary password must be changed at the next sign-in")
	}

	// X-Command-Id never replays the answer: a second reset is a new password.
	again := f.doWithHeaders(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/password-resets", owner.AccessToken, nil,
		map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-00000000c0de"})
	f.wantStatus(t, "second reset", again, http.StatusCreated)
	if decodeInto[ports.TemporaryPasswordResponse](t, again.body).TemporaryPassword == got.TemporaryPassword {
		t.Fatal("a second reset answered the same temporary password")
	}
}

func TestE2E_AccountRecovery_WhoMayResetAPassword(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "resetwho")
	m := f.createMember(t, owner, "rep")
	repTok := f.loginToken(t, m.email, m.password)
	path := func(id string) string { return "/api/v1/users/" + id + "/password-resets" }

	f.wantForbidden(t, "a rep without identity.users.update", f.authedJSON(t, http.MethodPost, path(owner.MembershipID), repTok, nil),
		http.StatusForbidden, ports.ErrCodeForbidden)
	f.wantForbidden(t, "the owner on themself", f.authedJSON(t, http.MethodPost, path(owner.MembershipID), owner.AccessToken, nil),
		http.StatusForbidden, ports.ErrCodeSelfModificationForbidden)

	// An owner's sign-in is LeadKart staff's: the platform route resets it.
	op := f.mintPlatformToken(t, "")
	r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+owner.PersonID+"/password-resets", op, nil)
	f.wantStatus(t, "staff reset of the owner", r, http.StatusCreated)
	if s := f.refreshStatus(t, owner.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("owner refresh after the staff reset: %d, want 401", s)
	}
}

func TestE2E_AccountRecovery_AdminEditsAMembersEmail(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "emailedit")
	m := f.createMember(t, owner, "moved")
	other := f.createMember(t, owner, "taken")
	before := f.loginPair(t, m.email, m.password)
	path := "/api/v1/users/" + m.membershipID + "/email"

	f.wantForbidden(t, "an address in use", f.authedJSON(t, http.MethodPut, path, owner.AccessToken, ports.ChangeUserEmailRequest{Email: other.email}),
		http.StatusConflict, ports.ErrCodeEmailTaken)
	f.wantForbidden(t, "the same address", f.authedJSON(t, http.MethodPut, path, owner.AccessToken, ports.ChangeUserEmailRequest{Email: m.email}),
		http.StatusUnprocessableEntity, ports.ErrCodeEmailSame)

	newAddr := "moved-new-" + m.membershipID[len(m.membershipID)-8:] + "@e2e.test"
	r := f.authedJSON(t, http.MethodPut, path, owner.AccessToken, ports.ChangeUserEmailRequest{Email: newAddr})
	f.wantStatus(t, "edit", r, http.StatusOK)
	if u := decodeInto[ports.UserDto](t, r.body); u.Email != newAddr {
		t.Fatalf("answered email %q, want %q", u.Email, newAddr)
	}
	if s := f.refreshStatus(t, before.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("refresh after the email edit: %d, want 401", s)
	}
	f.loginToken(t, newAddr, m.password) // signs in with the new address
}

func TestE2E_AccountRecovery_EmailChangeRequestWorkflow(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "ecr")
	m := f.createMember(t, owner, "asker")
	repTok := f.loginToken(t, m.email, m.password)
	newAddr := "asker-new-" + m.membershipID[len(m.membershipID)-8:] + "@e2e.test"

	// The member asks; it is the company's to decide.
	r := f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests", repTok,
		ports.CreateEmailChangeRequestRequest{NewEmail: newAddr, Reason: "My work address changed"})
	f.wantStatus(t, "create", r, http.StatusCreated)
	req := decodeInto[ports.EmailChangeRequestDto](t, r.body)
	if req.State != "pending" || req.Approver != "company" || req.NewEmail != newAddr || req.CurrentEmail != m.email {
		t.Fatalf("created %+v", req)
	}

	// Nobody decides their own; the member sees their own; the owner's queue holds it.
	f.wantForbidden(t, "self approve", f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", repTok, nil),
		http.StatusForbidden, ports.ErrCodeSelfModificationForbidden)
	mine := decodeInto[ports.ListEmailChangeRequestsResponse](t, f.authedJSON(t, http.MethodGet, "/api/v1/email-change-requests", repTok, nil).body)
	if len(mine.Requests) != 1 || mine.Requests[0].ID != req.ID {
		t.Fatalf("the requester's list: %+v", mine)
	}
	queue := decodeInto[ports.ListEmailChangeRequestsResponse](t,
		f.authedJSON(t, http.MethodGet, "/api/v1/email-change-requests?role=approver", owner.AccessToken, nil).body)
	if len(queue.Requests) != 1 || queue.Requests[0].ID != req.ID {
		t.Fatalf("the owner's queue: %+v", queue)
	}

	// A deny needs its reason.
	f.wantStatus(t, "deny without a body", f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/deny", owner.AccessToken, nil),
		http.StatusBadRequest)

	// The owner approves: the email changes and the member signs in with it.
	r = f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", owner.AccessToken, nil)
	f.wantStatus(t, "approve", r, http.StatusOK)
	if got := decodeInto[ports.EmailChangeRequestDto](t, r.body); got.State != "approved" || got.DecidedByMembershipID != owner.MembershipID {
		t.Fatalf("approved %+v", got)
	}
	f.wantForbidden(t, "a second decision", f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", owner.AccessToken, nil),
		http.StatusConflict, ports.ErrCodeEmailChangeRequestNotPending)
	f.loginToken(t, newAddr, m.password)
}

func TestE2E_AccountRecovery_AnOwnersRequestIsStaffs(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "ecrown")
	newAddr := "owner-new-" + owner.MembershipID[len(owner.MembershipID)-8:] + "@e2e.test"

	r := f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests", owner.AccessToken,
		ports.CreateEmailChangeRequestRequest{NewEmail: newAddr, Reason: "New domain"})
	f.wantStatus(t, "create", r, http.StatusCreated)
	req := decodeInto[ports.EmailChangeRequestDto](t, r.body)
	if req.Approver != "platform" {
		t.Fatalf("an owner's request approver %q, want platform", req.Approver)
	}

	op := f.mintPlatformToken(t, "")
	queue := decodeInto[ports.ListEmailChangeRequestsResponse](t, f.authedJSON(t, http.MethodGet, "/api/v1/platform/email-change-requests", op, nil).body)
	found := false
	for _, q := range queue.Requests {
		found = found || q.ID == req.ID
	}
	if !found {
		t.Fatalf("the staff queue misses the owner's request: %+v", queue)
	}
	r = f.authedJSON(t, http.MethodPost, "/api/v1/platform/email-change-requests/"+req.ID+"/deny", op,
		ports.DenyEmailChangeRequestRequest{DecisionReason: "Ask from the company domain"})
	f.wantStatus(t, "staff deny", r, http.StatusOK)
	if got := decodeInto[ports.EmailChangeRequestDto](t, r.body); got.State != "denied" || !got.DecidedByStaff || got.DecisionReason != "Ask from the company domain" {
		t.Fatalf("denied %+v", got)
	}

	// The requester withdraws a new one.
	r = f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests", owner.AccessToken,
		ports.CreateEmailChangeRequestRequest{NewEmail: newAddr, Reason: "Again"})
	f.wantStatus(t, "second create", r, http.StatusCreated)
	second := decodeInto[ports.EmailChangeRequestDto](t, r.body)
	r = f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+second.ID+"/cancel", owner.AccessToken, nil)
	f.wantStatus(t, "cancel", r, http.StatusOK)
	if got := decodeInto[ports.EmailChangeRequestDto](t, r.body); got.State != "cancelled" || got.CancelCause != "withdrawn" {
		t.Fatalf("cancelled %+v", got)
	}
}
