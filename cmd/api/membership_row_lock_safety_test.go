//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
//
// arch-test:no-synctest — the races cross the real pgx pool and Postgres row
// locks; a virtual clock cannot order them.

// ADR 0069 / hierarchy round 4, I1: every writer of a membership serialises on
// the membership row. A profile transaction that loaded a member before an
// authority change committed must not write that stale snapshot back over the
// change. Each test interleaves one slow profile transaction (holding a stale
// load) with a real authority command over HTTP, both really committing.
// Safety layer: the membership row lock and the last-owner guard, ordered by real transactions over HTTP.

package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const staleProfileMessage = "profile edited under a stale load"

// The statements the competing commands queue on, as pg_stat_activity shows them
// (the sqlc query name is part of the statement text).
const (
	membershipRowLoad = "%GetMembershipByIDForUpdate%"
	personRowLoad     = "%GetPersonByIDForUpdate%"
	loginRowLoad      = "%GetMembershipLoginForUpdate%"
)

// lockHolder is a transaction that holds a row lock under test while it keeps a
// stale load, until the test releases it.
type lockHolder struct {
	pid     uint32 // the holder transaction's backend pid
	release chan struct{}
	done    chan struct{} // closed once the holder has committed (or failed) and returned
}

// holdRowLock runs run on its own goroutine. run calls hold(ctx) right after its
// transaction (the one in ctx) took the row lock under test; hold reports that
// transaction's pid and blocks until the test releases it. holdRowLock returns
// once hold was reached.
func holdRowLock(t *testing.T, what string, run func(hold func(ctx context.Context) error) error) lockHolder {
	t.Helper()
	h := lockHolder{release: make(chan struct{}), done: make(chan struct{})}
	pids := make(chan uint32, 1)
	go func() {
		defer close(h.done)
		err := run(func(ctx context.Context) error {
			tx, ok := pg.TxFromContext(ctx)
			if !ok {
				return errors.New("no transaction in the context: the holder's pid is unknown")
			}
			pids <- tx.Conn().PgConn().PID()
			// A test that dies before it releases the holder cancels ctx (t.Context()), so the
			// holder rolls back and gives its connection back instead of hanging the pool's cleanup.
			select {
			case <-h.release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if err != nil && t.Context().Err() == nil { // an ended test already reported why
			t.Errorf("%s: %v", what, err)
		}
	}()
	select {
	case h.pid = <-pids:
	case <-h.done:
		t.Fatalf("%s returned before it held the row lock", what)
	}
	return h
}

// requireQueued proves the competing request queued behind the holder on a
// statement matching queryLike (instead of going through while the holder keeps
// its stale load), then releases the holder and waits for both, whatever the
// verdict, so nothing outlives the test.
func (h lockHolder) requireQueued(t *testing.T, f e2eFixture, queryLike string, requestDone <-chan struct{}) {
	t.Helper()
	dsn, ok := ownerDSNs.Load(f.Pool)
	err := errors.New("no owner DSN for this fixture")
	if ok {
		err = pgtest.RequireQueued(t.Context(), dsn.(string), queryLike, h.pid, requestDone)
	}
	close(h.release)
	<-h.done
	<-requestDone
	if err != nil {
		t.Fatalf("the competing request must queue behind the held row lock: %v", err)
	}
}

// sendInBackground sends the request on its own goroutine (it waits behind a
// held row lock while the test proves it queued). The answer is in *resp once
// done closes.
func (f e2eFixture) sendInBackground(t *testing.T, method, path, token string, body any) (resp *httpResp, done <-chan struct{}) {
	t.Helper()
	return f.sendInBackgroundWith(t, method, path, token, body, nil)
}

// sendInBackgroundWith is sendInBackground with request headers (an operator's scope).
func (f e2eFixture) sendInBackgroundWith(t *testing.T, method, path, token string, body any, headers map[string]string) (resp *httpResp, done <-chan struct{}) {
	t.Helper()
	resp = new(httpResp)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		r, err := f.tryDo(t.Context(), method, path, token, body, headers)
		if err != nil {
			t.Errorf("%s %s: %v", method, path, err)
			return
		}
		*resp = r
	}()
	return resp, finished
}

// slowProfileUpdate starts a profile update through the membership repository
// that holds the member's row lock with its loaded snapshot until released, then
// writes that (by then stale) snapshot and commits. Its transaction is the
// ambient one, so the test knows its pid; the repository joins it.
func slowProfileUpdate(t *testing.T, f e2eFixture, tenantID, membershipID string) lockHolder {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	repo := adapters.NewMembershipRepository(f.Pool, tx)
	return holdRowLock(t, "slow profile update", func(hold func(context.Context) error) error {
		return tx.WithinTenantTx(t.Context(), tenantID, func(ctx context.Context) error {
			return repo.UpdateByID(ctx, tenant.ID(tenantID), membership.ID(membershipID), func(m *membership.Membership) (bool, error) {
				if err := hold(ctx); err != nil {
					return false, err
				}
				if err := m.UpdateProfile("Regional Head", "Sales", staleProfileMessage, time.Now()); err != nil {
					return false, err
				}
				return true, nil
			})
		})
	})
}

func TestSafety_MembershipRowLock_ProfileEditCannotUndoRoleRevoke(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "rowlock-role")
	exec := f.createMember(t, owner, "exec")
	execRole := f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	f.assignRole(t, owner.AccessToken, exec.membershipID, execRole)

	profile := slowProfileUpdate(t, f, owner.TenantID, exec.membershipID)
	r, revoked := f.sendInBackground(t, http.MethodDelete, "/api/v1/users/"+exec.membershipID+"/roles/"+execRole, owner.AccessToken, nil)
	profile.requireQueued(t, f, membershipRowLoad, revoked)
	if r.status != http.StatusOK {
		t.Fatalf("revoke: %d %s", r.status, r.body)
	}
	u := f.getUser(t, owner.AccessToken, exec.membershipID)
	if slices.Contains(u.RoleIDs, execRole) {
		t.Fatalf("the member still holds the revoked role %v: a profile edit undid an authority decision that was answered 204", u.RoleIDs)
	}
	if u.StatusMessage != staleProfileMessage {
		t.Errorf("the profile edit itself was lost: status message %q", u.StatusMessage)
	}
}

func TestSafety_MembershipRowLock_ProfileEditCannotUndoDeactivate(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "rowlock-deact")
	exec := f.createMember(t, owner, "exec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))

	profile := slowProfileUpdate(t, f, owner.TenantID, exec.membershipID)
	r, deactivated := f.sendInBackground(t, http.MethodPost, "/api/v1/users/"+exec.membershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "row lock race"})
	profile.requireQueued(t, f, membershipRowLoad, deactivated)
	if r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}
	if u := f.getUser(t, owner.AccessToken, exec.membershipID); u.Status != "left" {
		t.Fatalf("status = %q after a 204 deactivate: a profile edit reactivated the member", u.Status)
	}
}

// TestSafety_MembershipRowLock_ProfileEditCannotLeaveTenantWithoutOwner is the
// no-malice interleaving: HR edits owner O1's profile (loaded while O1 was
// inactive); meanwhile O2 reactivates O1 and O1 deactivates O2. The stale
// profile write must not put O1 back to inactive: the tenant keeps an owner.
func TestSafety_MembershipRowLock_ProfileEditCannotLeaveTenantWithoutOwner(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	o2 := f.registerAndLogin(t, "rowlock-owner")
	ownerRole := f.roleIDByName(t, o2.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
	o1 := f.addSecondOwner(t, o2, "owner-one")
	adminM := f.createMember(t, o2, "observer")
	f.assignRole(t, o2.AccessToken, adminM.membershipID, f.roleIDByName(t, o2.AccessToken, role.SystemRoles.Tenant.Administrator))
	observer := f.loginToken(t, adminM.email, adminM.password)
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+o1.membershipID+"/departures", o2.AccessToken,
		ports.MarkUserLeftRequest{Reason: "setup: O1 inactive"}); r.status != http.StatusOK {
		t.Fatalf("deactivate O1: %d %s", r.status, r.body)
	}

	profile := slowProfileUpdate(t, f, o2.TenantID, o1.membershipID)
	// LeadKart staff reactivate O1 (an owner's reactivation is theirs, RR2-C1): the request
	// queues behind the stale profile load, which commits first. Then O1 (now active, signed in
	// with the temporary password) deactivates O2.
	reactivate, reactivated := f.sendInBackgroundWith(t, http.MethodPost, "/api/v1/users/"+o1.membershipID+"/reactivate", f.staffOperator(t), nil, scopeHdr(o2.TenantID))
	profile.requireQueued(t, f, membershipRowLoad, reactivated)
	if reactivate.status != http.StatusCreated {
		t.Fatalf("reactivate O1: %d %s", reactivate.status, reactivate.body)
	}
	o1Tok := f.signInAfterReactivation(t, o1.personID, o1.email, decodeInto[ports.ReactivateUserResponse](t, reactivate.body).TemporaryPassword)
	deactivate := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+o2.MembershipID+"/departures", o1Tok,
		ports.MarkUserLeftRequest{Reason: "owner swap"})
	if deactivate.status != http.StatusOK {
		t.Fatalf("O1 deactivates O2: %d %s", deactivate.status, deactivate.body)
	}
	if got := f.activeOwners(t, observer, ownerRole); got < 1 {
		t.Fatalf("the tenant has no active owner left (%d): a stale profile write overwrote the reactivation", got)
	}
}

// TestE2E_Overrides_DuplicateRevokedIsOneAndOverlapIsAFieldError: the same
// revoked name twice is accepted (stored once, no 500); a name in both lists
// answers 422 validation_failed naming the field, and changes nothing.
func TestE2E_Overrides_DuplicateRevokedIsOneAndOverlapIsAFieldError(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "overrides-dup")
	exec := f.createMember(t, owner, "exec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	const name = "crm.leads.read"
	path := "/api/v1/users/" + exec.membershipID + "/permission-overrides"

	r := f.authedJSON(t, http.MethodPatch, path, owner.AccessToken,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{name, name}})
	if r.status != http.StatusOK {
		t.Fatalf("duplicate revoked name: %d %s, want 200", r.status, r.body)
	}
	r = f.authedJSON(t, http.MethodPatch, path, owner.AccessToken,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{name}, Revoked: []string{name}})
	if r.status != http.StatusUnprocessableEntity {
		t.Fatalf("name in both lists: %d %s, want 422", r.status, r.body)
	}
	er := decodeError(t, r.body)
	if er.Error != "validation_failed" || len(er.Errors["revoked"]) != 1 || er.Errors["revoked"][0] != "also_granted" {
		t.Fatalf("422 body = %s, want validation_failed with errors.revoked = [also_granted]", r.body)
	}
}

// TestSafety_LoginRowLock_StampRotationCannotRevertAPasswordChange: the login aggregate is
// persisted whole (UpdateMembershipLogin rewrites every column), so a writer holding a stale
// load — here a stamp rotation — must not write back the old password hash over a password
// change that committed meanwhile (ADR 0079 amendment: the credential is the company's login).
func TestSafety_LoginRowLock_StampRotationCannotRevertAPasswordChange(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "personlock")
	tx := pg.NewTransactor(f.Pool)
	logins := adapters.NewLoginRepository(f.Pool, tx)
	ownerLogin := login.Owner{MembershipID: membership.ID(owner.MembershipID), PersonID: person.ID(owner.PersonID), TenantID: tenant.ID(owner.TenantID)}

	rotation := holdRowLock(t, "slow stamp rotation", func(hold func(context.Context) error) error {
		return tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			return logins.UpdateByID(ctx, ownerLogin, func(l *login.Login) (bool, error) {
				if err := hold(ctx); err != nil {
					return false, err
				}
				return true, l.RotateSecurityStamp("role_revoked", time.Now())
			})
		})
	})
	newPassword := owner.Password + "-v2"
	r, changed := f.sendInBackground(t, http.MethodPost, "/api/v1/auth/change-password", owner.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: owner.Password, NewPassword: newPassword})
	rotation.requireQueued(t, f, loginRowLoad, changed)
	if r.status != http.StatusNoContent {
		t.Fatalf("change-password: %d %s", r.status, r.body)
	}
	if lr := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: owner.Email, Password: newPassword, DeviceLabel: "e2e"}); lr.status != http.StatusOK {
		t.Fatalf("login with the NEW password: %d %s — a stale login write reverted the password change", lr.status, lr.body)
	}
}

// TestSafety_PersonChangeGuard_ReactivationCannotCommitBetweenTheCheckAndTheChange:
// the guard lists a person's memberships and, finding no active one, used to
// apply the person-level change with no lock at all, so a reactivation of that
// person in another tenant could commit between the check and the change and
// leave that tenant with an owner nobody guarded. The guard now holds the person
// row for the change (reactivation takes the same row first), so the membership
// set the guard checked is the set the change sees.
func TestSafety_PersonChangeGuard_ReactivationCannotCommitBetweenTheCheckAndTheChange(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	q := f.registerAndLogin(t, "guard-race")
	p := f.addSecondOwner(t, q, "owner-p")
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+p.membershipID+"/departures", q.AccessToken,
		ports.MarkUserLeftRequest{Reason: "setup: P inactive"}); r.status != http.StatusOK {
		t.Fatalf("deactivate P: %d %s", r.status, r.body)
	}
	tx := pg.NewTransactor(f.Pool)
	memberships := adapters.NewMembershipRepository(f.Pool, tx)
	guard := command.NewPersonChangeGuard(tx, adapters.NewAuthorityLockPG(), memberships, adapters.NewRoleRepository(f.Pool, tx),
		adapters.NewPersonRepository(f.Pool, tx), adapters.NewLoginRepository(f.Pool, tx), time.Now)

	var activeDuringChange bool
	change := holdRowLock(t, "guard.Run", func(hold func(context.Context) error) error {
		return guard.Run(t.Context(), person.ID(p.personID), func(ctx context.Context) error {
			if err := hold(ctx); err != nil {
				return err
			}
			// Read what is COMMITTED right now, from outside the guard's transaction.
			all, err := memberships.ListAllForPerson(t.Context(), person.ID(p.personID))
			if err != nil {
				return err
			}
			for _, m := range all {
				activeDuringChange = activeDuringChange || m.Status() == membership.StatusActive
			}
			return nil
		})
	})
	// an owner's reactivation is staff's (RR2-C1)
	r, reactivated := f.sendInBackgroundWith(t, http.MethodPost, "/api/v1/users/"+p.membershipID+"/reactivate", f.staffOperator(t), nil, scopeHdr(q.TenantID))
	change.requireQueued(t, f, personRowLoad, reactivated)
	if r.status != http.StatusCreated {
		t.Fatalf("reactivate P: %d %s, want 201 (it may only wait for the guarded change, not fail)", r.status, r.body)
	}
	if activeDuringChange {
		t.Fatal("a reactivation committed while the guard was applying a person-level change it had checked against a membership set without it")
	}
}
