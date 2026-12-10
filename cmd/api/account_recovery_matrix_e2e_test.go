//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; every request carries t.Context(), the two races join
// their goroutines before the test reads anything, and the polls are bounded by waitFor (15s).
//
// arch-test:no-synctest — HTTP round trips and Postgres; the races are real concurrency, and
// the notices travel command -> outbox -> forwarder -> router -> subscriber.
//
// arch-test:raw-sql-justified — reads a request's stored state where no route shows it (a
// cancelled or a non-decider's request), seeds a pending request in a company the person left
// (a state no route can leave behind any more), and counts the holders of an address after a
// race; all in a platform-scope transaction.

package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

// The authorization matrix of the account-recovery security review (ACR-I5) over the real
// wiring: who may reset, re-address and decide; what a non-decider, another company, a
// foreign X-Tenant-Id and a company token on the platform routes learn; and the races.

// recoveryWorld is one company with the personas of the matrix.
type recoveryWorld struct {
	f                 e2eFixture
	owner             registeredTenant
	admin, admin2, hr createdMember
	adminTok, hrTok   string
	exec, exec2       createdMember
	execTok, exec2Tok string
}

func newRecoveryWorld(t *testing.T, f e2eFixture, prefix string) recoveryWorld {
	t.Helper()
	w := recoveryWorld{f: f, owner: f.registerAndLogin(t, prefix)}
	tok := w.owner.AccessToken
	roleID := func(name string) string { return f.roleIDByName(t, tok, name) }
	member := func(name, roleID string) createdMember {
		m := f.createMember(t, w.owner, name)
		f.assignRole(t, tok, m.membershipID, roleID)
		return m
	}
	w.admin = member("admin", roleID(role.SystemRoles.Tenant.Administrator))
	w.admin2 = member("admin2", roleID(role.SystemRoles.Tenant.Administrator))
	// A Manager-tier HR role holding identity.users.update: edits profiles, never a sign-in (ACR-C1).
	hrRole := f.customRole(t, tok, "People Desk", role.HierarchyLevelManager)
	for _, perm := range []string{permission.IdentityPermissions.Users.View, permission.IdentityPermissions.Users.Update, "notifications.inbox.read"} {
		if r := f.grantRolePerm(t, tok, hrRole, perm); r.status != http.StatusOK {
			t.Fatalf("grant %s to the HR role: %d %s", perm, r.status, r.body)
		}
	}
	w.hr = member("hr", hrRole)
	w.exec = member("exec", roleID(role.SystemRoles.Tenant.SalesExecutive))
	w.exec2 = member("exec2", roleID(role.SystemRoles.Tenant.SalesExecutive))
	w.adminTok = f.loginToken(t, w.admin.email, w.admin.password)
	w.hrTok = f.loginToken(t, w.hr.email, w.hr.password)
	w.execTok = f.loginToken(t, w.exec.email, w.exec.password)
	w.exec2Tok = f.loginToken(t, w.exec2.email, w.exec2.password)
	return w
}

func freshAddress(prefix string) string {
	id := ids.NewV7().String()
	return prefix + "-" + id[len(id)-12:] + "@e2e.test"
}

// askEmailChange creates the caller's request and answers it.
func (f e2eFixture) askEmailChange(t *testing.T, tok, newEmail string) ports.EmailChangeRequestDto {
	t.Helper()
	r := f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests", tok,
		ports.CreateEmailChangeRequestRequest{NewEmail: newEmail, Reason: "My work address changed"})
	f.wantStatus(t, "create a request", r, http.StatusCreated)
	return decodeInto[ports.EmailChangeRequestDto](t, r.body)
}

// asPlatform runs fn in a platform-scope transaction of the test's pool (RLS binds it too)
// and commits.
func (f e2eFixture) asPlatform(t *testing.T, fn func(tx pgx.Tx) error) {
	t.Helper()
	tx, err := f.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `SELECT set_config('app.is_platform', 'true', true)`); err != nil {
		t.Fatalf("platform scope: %v", err)
	}
	if err := fn(tx); err != nil {
		t.Fatalf("platform transaction: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// storedRequest reads a request's state and cancel cause from the table, so a test reads a
// row no route would show it.
func (f e2eFixture) storedRequest(t *testing.T, id string) (state, cancelCause string) {
	t.Helper()
	var cause *string
	f.asPlatform(t, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT state, cancel_cause FROM identity.email_change_requests WHERE id = $1`, id).Scan(&state, &cause)
	})
	if cause != nil {
		cancelCause = *cause
	}
	return state, cancelCause
}

// staffTokenOf mints a platform-operator token for a company's owner (the stamp of their login
// there and their session in it), so a test can make a company member act as LeadKart staff too.
func (f e2eFixture) staffTokenOf(t *testing.T, r registeredTenant) string {
	t.Helper()
	p := permission.IdentityPermissions
	session, stamp := identitytest.Session(t, f.Pool, r.PersonID, tenant.ID(r.TenantID))
	tok, err := f.Issuer.Issue(jwt.IssueArgs{
		PersonID: r.PersonID, TenantID: r.TenantID, TenantSlug: "platform", MembershipID: r.MembershipID,
		SecurityStamp: stamp, FamilyID: session,
		IsPlatform: true, Permissions: []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage},
	})
	if err != nil {
		t.Fatalf("mint staff token: %v", err)
	}
	return tok
}

// identityStream is every Identity event the production forwarder relayed, as its body.
type identityStream struct {
	mu   sync.Mutex
	seen []string
}

func (s *identityStream) bodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

// runEmailChangeNotices starts the forwarder, a router hosting the email-change notices bound
// as cmd/worker binds them, and an in-process subscriber that keeps every Identity event.
func runEmailChangeNotices(t *testing.T, f e2eFixture) *identityStream {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	log := silentLogger()
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(f.Pool, tx), time.Now,
		func() notification.ID { return notification.ID(uuid.NewString()) })
	holders := identityadapters.NewPermissionHolderReader(f.Pool, tx)
	sub := notificationssubscribers.NewEmailChangeSubscriber(create, bridges.EmailChangeApprovers{
		Holders: holders, Tenants: identityadapters.NewTenantRepository(f.Pool, tx), SuperUsers: holders,
	}, log)
	stack := policyStack{pool: f.Pool, tx: tx, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.pubsub.Close() })
	stream := &identityStream{}
	msgs, err := stack.pubsub.Subscribe(t.Context(), "identity.events")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for m := range msgs {
			stream.mu.Lock()
			stream.seen = append(stream.seen, string(m.Payload))
			stream.mu.Unlock()
			m.Ack()
		}
	}()
	stack.runRouter(t, notificationssubscribers.Handlers(nil, nil, nil, nil, nil, nil, nil, nil, sub))
	forwarder, err := messaging.NewOutboxForwarder(f.Pool, stack.pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { _ = forwarder.Close() })
	return stream
}

// raceTwo fires both requests at the same instant and answers both responses.
func (f e2eFixture) raceTwo(t *testing.T, a, b func(ctx context.Context) (httpResp, error)) (httpResp, httpResp) {
	t.Helper()
	var ra, rb httpResp
	var ea, eb error
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); <-start; ra, ea = a(t.Context()) }()
	go func() { defer wg.Done(); <-start; rb, eb = b(t.Context()) }()
	close(start)
	wg.Wait()
	if ea != nil || eb != nil {
		t.Fatalf("race: %v / %v", ea, eb)
	}
	return ra, rb
}

func TestE2E_AccountRecovery_WhoMayChangeAMembersSignIn(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrwho")
	reset := func(id string) string { return "/api/v1/users/" + id + "/password-resets" }
	edit := func(id string) string { return "/api/v1/users/" + id + "/email" }
	body := ports.ChangeUserEmailRequest{Email: freshAddress("never")}

	for _, c := range []struct {
		what, tok, method, path string
		body                    any
		status                  int
		code                    string
	}{
		{"a Manager-tier holder of users.update resets", w.hrTok, http.MethodPost, reset(w.exec.membershipID), nil, http.StatusForbidden, ports.ErrCodeAdminTierRequired},
		{"a Manager-tier holder of users.update re-addresses", w.hrTok, http.MethodPut, edit(w.exec.membershipID), body, http.StatusForbidden, ports.ErrCodeAdminTierRequired},
		{"an Administrator resets a peer Administrator", w.adminTok, http.MethodPost, reset(w.admin2.membershipID), nil, http.StatusForbidden, ports.ErrCodeInsufficientRank},
		{"an Administrator re-addresses a peer Administrator", w.adminTok, http.MethodPut, edit(w.admin2.membershipID), body, http.StatusForbidden, ports.ErrCodeInsufficientRank},
		{"an executive resets upward", w.execTok, http.MethodPost, reset(w.admin.membershipID), nil, http.StatusForbidden, ports.ErrCodeForbidden},
		{"an executive re-addresses upward", w.execTok, http.MethodPut, edit(w.admin.membershipID), body, http.StatusForbidden, ports.ErrCodeForbidden},
		{"an Administrator resets the owner", w.adminTok, http.MethodPost, reset(w.owner.MembershipID), nil, http.StatusForbidden, ports.ErrCodeStaffAuthorityRequired},
		{"an Administrator re-addresses the owner", w.adminTok, http.MethodPut, edit(w.owner.MembershipID), body, http.StatusForbidden, ports.ErrCodeStaffAuthorityRequired},
		{"the owner re-addresses themself", w.owner.AccessToken, http.MethodPut, edit(w.owner.MembershipID), body, http.StatusForbidden, ports.ErrCodeSelfModificationForbidden},
	} {
		f.wantForbidden(t, c.what, f.authedJSON(t, c.method, c.path, c.tok, c.body), c.status, c.code)
	}

	// The Administrator tier does reset and re-address a member below it.
	f.wantStatus(t, "an Administrator resets an executive", f.authedJSON(t, http.MethodPost, reset(w.exec.membershipID), w.adminTok, nil), http.StatusCreated)
	f.wantStatus(t, "an Administrator re-addresses an executive",
		f.authedJSON(t, http.MethodPut, edit(w.exec2.membershipID), w.adminTok, ports.ChangeUserEmailRequest{Email: freshAddress("moved")}), http.StatusOK)

	// A leaver's sign-in is nobody's in the company: 409 user_inactive on both.
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+w.hr.membershipID+"/departures", w.owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}
	f.wantForbidden(t, "a reset of a leaver", f.authedJSON(t, http.MethodPost, reset(w.hr.membershipID), w.adminTok, nil), http.StatusConflict, ports.ErrCodeUserInactive)
	f.wantForbidden(t, "an edit of a leaver", f.authedJSON(t, http.MethodPut, edit(w.hr.membershipID), w.adminTok, body), http.StatusConflict, ports.ErrCodeUserInactive)
}

func TestE2E_AccountRecovery_ForeignScopeAndPlatformRoutesAreRefused(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrscope")
	req := f.askEmailChange(t, w.execTok, freshAddress("scoped"))
	op := f.mintPlatformToken(t, "")
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/api/v1/users/" + w.exec.membershipID + "/password-resets", nil},
		{http.MethodPut, "/api/v1/users/" + w.exec.membershipID + "/email", ports.ChangeUserEmailRequest{Email: freshAddress("scoped")}},
		{http.MethodPost, "/api/v1/email-change-requests", ports.CreateEmailChangeRequestRequest{NewEmail: freshAddress("scoped"), Reason: "scoped"}},
		{http.MethodGet, "/api/v1/email-change-requests", nil},
		{http.MethodGet, "/api/v1/email-change-requests/" + req.ID, nil},
		{http.MethodPost, "/api/v1/email-change-requests/" + req.ID + "/approve", nil},
		{http.MethodPost, "/api/v1/email-change-requests/" + req.ID + "/deny", ports.DenyEmailChangeRequestRequest{DecisionReason: "no"}},
		{http.MethodPost, "/api/v1/email-change-requests/" + req.ID + "/cancel", nil},
	} {
		r := f.doWithHeaders(t, rt.method, rt.path, op, rt.body, scopeHdr(w.owner.TenantID))
		if r.status != http.StatusForbidden || decodeErrorCode(t, r.body) != "tenant_scope_not_supported" {
			t.Errorf("%s %s under a foreign X-Tenant-Id: %d %s, want 403 tenant_scope_not_supported", rt.method, rt.path, r.status, r.body)
		}
	}

	p := permission.IdentityPermissions
	noManage := mintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView}, false)
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/platform/email-change-requests", nil},
		{http.MethodGet, "/api/v1/platform/email-change-requests/" + req.ID, nil},
		{http.MethodPost, "/api/v1/platform/email-change-requests/" + req.ID + "/approve", nil},
		{http.MethodPost, "/api/v1/platform/email-change-requests/" + req.ID + "/deny", ports.DenyEmailChangeRequestRequest{DecisionReason: "no"}},
		{http.MethodPost, "/api/v1/platform/persons/" + w.exec.personID + "/password-resets", nil},
		{http.MethodPut, "/api/v1/platform/persons/" + w.exec.personID + "/email", ports.ChangeUserEmailRequest{Email: freshAddress("plat")}},
	} {
		for who, tok := range map[string]string{"the company owner": w.owner.AccessToken, "an operator without platform.users.manage": noManage} {
			if r := f.authedJSON(t, rt.method, rt.path, tok, rt.body); r.status != http.StatusForbidden {
				t.Errorf("%s on %s %s: %d %s, want 403", who, rt.method, rt.path, r.status, r.body)
			}
		}
	}
	if state, _ := f.storedRequest(t, req.ID); state != "pending" {
		t.Fatalf("the refused calls changed the request: %s", state)
	}
}

func TestE2E_AccountRecovery_ANonDeciderLearnsNothingAboutARequest(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrhide")
	other := f.registerAndLogin(t, "acrother")
	req := f.askEmailChange(t, w.execTok, freshAddress("hidden"))
	base := "/api/v1/email-change-requests/" + req.ID

	notFound := func(what, method, path, tok string, body any) {
		t.Helper()
		f.wantForbidden(t, what, f.authedJSON(t, method, path, tok, body), http.StatusNotFound, ports.ErrCodeEmailChangeRequestNotFound)
	}
	deny := ports.DenyEmailChangeRequestRequest{DecisionReason: "no"}
	for _, verb := range []struct {
		method, suffix string
		body           any
	}{{http.MethodGet, "", nil}, {http.MethodPost, "/approve", nil}, {http.MethodPost, "/deny", deny}, {http.MethodPost, "/cancel", nil}} {
		notFound("another company's owner "+verb.method+verb.suffix, verb.method, base+verb.suffix, other.AccessToken, verb.body)
	}
	notFound("a peer reads it", http.MethodGet, base, w.exec2Tok, nil)
	notFound("a peer withdraws it", http.MethodPost, base+"/cancel", w.exec2Tok, nil)
	notFound("a Manager-tier holder of users.update reads it", http.MethodGet, base, w.hrTok, nil)
	notFound("a Manager-tier holder of users.update approves it", http.MethodPost, base+"/approve", w.hrTok, nil)
	f.wantForbidden(t, "the requester approves their own", f.authedJSON(t, http.MethodPost, base+"/approve", w.execTok, nil),
		http.StatusForbidden, ports.ErrCodeSelfModificationForbidden)

	// The Administrator reads and denies it; the company decided.
	f.wantStatus(t, "the Administrator reads it", f.authedJSON(t, http.MethodGet, base, w.adminTok, nil), http.StatusOK)
	r := f.authedJSON(t, http.MethodPost, base+"/deny", w.adminTok, ports.DenyEmailChangeRequestRequest{DecisionReason: "Use the company domain"})
	f.wantStatus(t, "the Administrator denies", r, http.StatusOK)
	if got := decodeInto[ports.EmailChangeRequestDto](t, r.body); got.State != "denied" || got.DecidedByMembershipID != w.admin.membershipID || got.DecidedByStaff {
		t.Fatalf("denied %+v", got)
	}
	// A decided request: still 404 to a non-decider, 409 to a decider.
	notFound("a Manager-tier holder on a decided request", http.MethodPost, base+"/approve", w.hrTok, nil)
	f.wantForbidden(t, "a second decision", f.authedJSON(t, http.MethodPost, base+"/approve", w.adminTok, nil),
		http.StatusConflict, ports.ErrCodeEmailChangeRequestNotPending)
}

func TestE2E_AccountRecovery_SupersedeLeaverAndPendingElsewhere(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrlife")

	// A second request of the caller in the company supersedes the first.
	first := f.askEmailChange(t, w.execTok, freshAddress("first"))
	second := f.askEmailChange(t, w.execTok, freshAddress("second"))
	if state, cause := f.storedRequest(t, first.ID); state != "cancelled" || cause != "superseded" {
		t.Fatalf("the first request: %s %s, want cancelled superseded", state, cause)
	}
	if state, _ := f.storedRequest(t, second.ID); state != "pending" {
		t.Fatalf("the second request: %s, want pending", state)
	}

	// A leaver's pending request is cancelled with the deactivation.
	leaving := f.askEmailChange(t, w.exec2Tok, freshAddress("leaving"))
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+w.exec2.membershipID+"/departures", w.owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}
	if state, cause := f.storedRequest(t, leaving.ID); state != "cancelled" || cause != "requester_left" {
		t.Fatalf("the leaver's request: %s %s, want cancelled requester_left", state, cause)
	}

	// A person with a pending request in a company they left (a row no route can leave behind
	// now: seeded) cannot open a second one where they are active: 409 email_change_pending.
	other := f.registerAndLogin(t, "acrprev")
	mover := f.createMember(t, other, "mover")
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+mover.membershipID+"/departures", other.AccessToken, ports.MarkUserLeftRequest{Reason: "moved"}); r.status != http.StatusOK {
		t.Fatalf("deactivate the mover: %d %s", r.status, r.body)
	}
	f.asPlatform(t, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `INSERT INTO identity.email_change_requests
			(id, tenant_id, created_by_membership_id, person_id, current_email, new_email, reason, approver, state, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, 'seeded', 'company', 'pending', now(), now())`,
			ids.NewV7().String(), other.TenantID, mover.membershipID, mover.personID, mover.email, freshAddress("stale"))
		return err
	})
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users", w.owner.AccessToken,
		ports.CreateUserRequest{Email: mover.email, Password: mover.password, FirstName: "mover", LastName: "Member"}); r.status != http.StatusCreated {
		t.Fatalf("the mover joins: %d %s", r.status, r.body)
	}
	moverTok := f.loginToken(t, mover.email, mover.password)
	f.wantForbidden(t, "a request while one is pending elsewhere", f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests", moverTok,
		ports.CreateEmailChangeRequestRequest{NewEmail: freshAddress("mover"), Reason: "New address"}), http.StatusConflict, ports.ErrCodeEmailChangePending)
}

func TestE2E_AccountRecovery_StaffDecisions(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrstaff")
	runEmailChangeNotices(t, f)
	op := f.mintPlatformToken(t, "")

	// A new request tells its deciders (the Administrator tier above the requester), and only them.
	before := f.loginPair(t, w.exec.email, w.exec.password)
	addr := freshAddress("staffed")
	req := f.askEmailChange(t, before.AccessToken, addr)
	asked := func(tok string) int { return len(noticesOf(t, f, tok, "approval_requested")) }
	waitFor(t, "the Administrator is asked", func() bool { return asked(w.adminTok) == 1 })
	waitFor(t, "the owner is asked", func() bool { return asked(w.owner.AccessToken) == 1 })
	if n := noticesOf(t, f, w.adminTok, "approval_requested")[0]; n.DeepLink != "/approvals/queue/email-changes/"+req.ID {
		t.Fatalf("the Administrator's notice %+v", n)
	}
	if n := asked(w.hrTok) + asked(w.exec2Tok); n != 0 {
		t.Fatalf("%d notices to members who may not decide the request", n)
	}

	// Staff approve it: the email changes, every session ends, the requester is told.
	r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/email-change-requests/"+req.ID+"/approve", op, nil)
	f.wantStatus(t, "staff approve", r, http.StatusOK)
	if got := decodeInto[ports.EmailChangeRequestDto](t, r.body); got.State != "approved" || !got.DecidedByStaff || got.DecidedByMembershipID != "" {
		t.Fatalf("approved %+v", got)
	}
	if s := f.refreshStatus(t, before.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("refresh after the staff approval: %d, want 401", s)
	}
	f.evictStamp(t, w.exec.personID)
	execTok := f.loginToken(t, addr, w.exec.password)
	waitFor(t, "the requester is told", func() bool { return len(noticesOf(t, f, execTok, "email_change")) == 1 })

	// A staff edit cancels the person's pending request, whatever the company.
	pending := f.askEmailChange(t, w.exec2Tok, freshAddress("pending"))
	f.wantStatus(t, "staff edit", f.authedJSON(t, http.MethodPut, "/api/v1/platform/persons/"+w.exec2.personID+"/email", op,
		ports.ChangeUserEmailRequest{Email: freshAddress("edited")}), http.StatusOK)
	if state, cause := f.storedRequest(t, pending.ID); state != "cancelled" || cause != "email_changed" {
		t.Fatalf("the pending request after a staff edit: %s %s, want cancelled email_changed", state, cause)
	}

	// Staff never decide their own request.
	own := f.askEmailChange(t, w.owner.AccessToken, freshAddress("own"))
	f.wantForbidden(t, "staff decide their own request", f.authedJSON(t, http.MethodPost, "/api/v1/platform/email-change-requests/"+own.ID+"/approve",
		f.staffTokenOf(t, w.owner), nil), http.StatusForbidden, ports.ErrCodeSelfModificationForbidden)

	// Another staff member's request is a super user's only.
	plat := f.registerPlatformTenant(t)
	staffer := f.createMember(t, plat, "staffer")
	stafferTok := f.loginToken(t, staffer.email, staffer.password)
	staffReq := f.askEmailChange(t, stafferTok, freshAddress("staffer"))
	colleague := f.createMember(t, plat, "colleague")
	f.loginToken(t, colleague.email, colleague.password) // a session for the minted token
	p := permission.IdentityPermissions
	colleagueTok := f.mintMemberToken(t, plat, colleague, p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage)
	f.wantForbidden(t, "an operator decides a staff member's request", f.authedJSON(t, http.MethodPost,
		"/api/v1/platform/email-change-requests/"+staffReq.ID+"/approve", colleagueTok, nil), http.StatusForbidden, ports.ErrCodeInsufficientRank)
	if state, _ := f.storedRequest(t, staffReq.ID); state != "pending" {
		t.Fatalf("the staff member's request after the refusal: %s, want pending", state)
	}
}

// Re-review RR-M3, RR-M2 and RR-M5: a request staff decide travels command -> outbox ->
// forwarder -> router -> subscriber to the platform tenant's holders of platform.users.manage;
// in the platform tenant only a super user decides, so only super users are told. A staff
// member reads one request the way the queue lists it.
func TestE2E_AccountRecovery_StaffAreToldOnlyOfTheRequestsTheyMayDecide(t *testing.T) {
	f := newE2EFixture(t)
	runEmailChangeNotices(t, f)
	p := permission.IdentityPermissions
	plat := f.registerPlatformTenant(t)
	super := f.addSeededRoleMember(t, plat, "super", seededRole{name: "Support Super", level: 1, superAdmin: true,
		perms: []string{p.Notifications.Inbox.Read}})
	desk := f.addSeededRoleMember(t, plat, "desk", seededRole{name: "Support Desk", level: role.HierarchyLevelAdmin,
		perms: []string{p.Platform.UsersView, p.Platform.UsersManage, p.Notifications.Inbox.Read}})
	staffer := f.addSeededRoleMember(t, plat, "staffer", seededRole{name: "Support Agent", level: role.HierarchyLevelDefault,
		perms: []string{p.Notifications.Inbox.Read}})
	superTok := f.loginToken(t, super.email, super.password)
	deskTok := f.loginToken(t, desk.email, desk.password)
	stafferTok := f.loginToken(t, staffer.email, staffer.password)
	company := f.registerAndLogin(t, "acrnotice")

	// A company owner's request (staff decide it): every holder of platform.users.manage.
	ownerReq := f.askEmailChange(t, company.AccessToken, freshAddress("owner"))
	// A staff member's request (their company's: the platform tenant's) and the platform
	// owner's (staff's): in the platform tenant, only the super users.
	stafferReq := f.askEmailChange(t, stafferTok, freshAddress("staffer"))
	platOwnerReq := f.askEmailChange(t, plat.AccessToken, freshAddress("platowner"))
	if ownerReq.Approver != "platform" || stafferReq.Approver != "company" || platOwnerReq.Approver != "platform" {
		t.Fatalf("approvers %s, %s, %s; want platform, company, platform", ownerReq.Approver, stafferReq.Approver, platOwnerReq.Approver)
	}
	asked := func(tok string) []string {
		links := []string{}
		for _, n := range noticesOf(t, f, tok, "approval_requested") {
			links = append(links, n.DeepLink)
		}
		slices.Sort(links)
		return links
	}
	staffLink := func(id string) string { return "/operator/email-change-requests/" + id }
	want := []string{staffLink(ownerReq.ID), "/approvals/queue/email-changes/" + stafferReq.ID, staffLink(platOwnerReq.ID)}
	slices.Sort(want)
	waitFor(t, "the super user is asked of all three", func() bool { return len(asked(superTok)) == len(want) })
	if got := asked(superTok); !slices.Equal(got, want) {
		t.Fatalf("the super user's notices %v, want %v", got, want)
	}
	if got := asked(deskTok); !slices.Equal(got, []string{staffLink(ownerReq.ID)}) {
		t.Fatalf("the support desk's notices %v, want only the company owner's request", got)
	}
	if n := len(asked(plat.AccessToken)) + len(asked(stafferTok)); n != 0 {
		t.Fatalf("%d notices to platform members who may not decide", n)
	}

	// Re-review 2 RR2-M5: a company request whose requester is then made a Company Owner moves to
	// staff, and staff are told it waits, through the same pipeline.
	member := f.createMember(t, company, "acrpromoted")
	promoted := f.askEmailChange(t, f.loginToken(t, member.email, member.password), freshAddress("promoted"))
	if promoted.Approver != "company" {
		t.Fatalf("the member's request approver %s, want company", promoted.Approver)
	}
	f.assignRole(t, company.AccessToken, member.membershipID, f.roleIDByName(t, company.AccessToken, role.SystemRoles.Tenant.CompanyOwner))
	wantDesk := []string{staffLink(ownerReq.ID), staffLink(promoted.ID)}
	slices.Sort(wantDesk)
	waitFor(t, "the desk is told of the promoted member's request", func() bool { return len(asked(deskTok)) == len(wantDesk) })
	if got := asked(deskTok); !slices.Equal(got, wantDesk) {
		t.Fatalf("the support desk's notices %v, want %v", got, wantDesk)
	}

	// The staff single read: the desk reads the request the notice links to.
	one := "/api/v1/platform/email-change-requests/"
	r := f.authedJSON(t, http.MethodGet, one+ownerReq.ID, deskTok, nil)
	f.wantStatus(t, "the staff read one request", r, http.StatusOK)
	if got := decodeInto[ports.EmailChangeRequestDto](t, r.body); got.ID != ownerReq.ID || got.State != "pending" || got.NewEmail != ownerReq.NewEmail {
		t.Fatalf("the staff read %+v, want %+v", got, ownerReq)
	}
	f.wantForbidden(t, "an unknown request", f.authedJSON(t, http.MethodGet, one+ids.NewV7().String(), deskTok, nil),
		http.StatusNotFound, ports.ErrCodeEmailChangeRequestNotFound)
	f.wantForbidden(t, "a malformed id", f.authedJSON(t, http.MethodGet, one+"not-a-uuid", deskTok, nil),
		http.StatusBadRequest, ports.ErrCodeInvalidEmailChangeRequestID)
}

func TestE2E_AccountRecovery_AnAddressTakenBeforeTheApprovalKeepsTheRequestPending(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrtaken")
	addr := freshAddress("contested")
	req := f.askEmailChange(t, w.execTok, addr)
	f.wantStatus(t, "another member takes the address", f.authedJSON(t, http.MethodPut, "/api/v1/users/"+w.exec2.membershipID+"/email", w.adminTok,
		ports.ChangeUserEmailRequest{Email: addr}), http.StatusOK)
	f.wantForbidden(t, "approve a taken address", f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", w.adminTok, nil),
		http.StatusConflict, ports.ErrCodeEmailTaken)
	if state, _ := f.storedRequest(t, req.ID); state != "pending" {
		t.Fatalf("the request after the refused approval: %s, want pending", state)
	}
	// An invalid request never answers email_taken (validated before the lookup, ACR-I1).
	f.wantForbidden(t, "an empty reason with a taken address", f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests", w.hrTok,
		ports.CreateEmailChangeRequestRequest{NewEmail: addr, Reason: ""}), http.StatusUnprocessableEntity, ports.ErrCodeEmailChangeRequestInvalid)
}

func TestE2E_AccountRecovery_ApproveRacingCancelDecidesOnce(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrrace")
	for round := range 3 {
		tok := w.execTok
		if round > 0 {
			f.evictStamp(t, w.exec.personID) // an approval ended the requester's sessions
			tok = f.loginToken(t, w.exec.email, w.exec.password)
			w.execTok = tok
		}
		req := f.askEmailChange(t, tok, freshAddress("race"))
		approve, cancel := f.raceTwo(t,
			func(ctx context.Context) (httpResp, error) {
				return f.tryDo(ctx, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", w.adminTok, nil, nil)
			},
			func(ctx context.Context) (httpResp, error) {
				return f.tryDo(ctx, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/cancel", tok, nil, nil)
			})
		state, _ := f.storedRequest(t, req.ID)
		switch {
		case approve.status == http.StatusOK && cancel.status == http.StatusConflict:
			if state != "approved" {
				t.Fatalf("round %d: approval won but the row is %s", round, state)
			}
			w.exec.email = req.NewEmail
		case cancel.status == http.StatusOK && approve.status == http.StatusConflict:
			if state != "cancelled" {
				t.Fatalf("round %d: the withdrawal won but the row is %s", round, state)
			}
		default:
			t.Fatalf("round %d: approve %d %s, cancel %d %s: want exactly one 200 and one 409", round, approve.status, approve.body, cancel.status, cancel.body)
		}
	}
}

// Owner (b), 2026-12-10 (ADR 0079 amendment fix round 1, I3): when two companies approve the same
// new address for their members, the first moves its member to the new person and the second is
// refused 409 email_taken (the address's person is current in the first company); its request stays
// pending, and a new request for the address is refused at creation (fix round 2). Nothing ever
// makes two persons with the address.
func TestE2E_AccountRecovery_TwoCompaniesApprovingOneAddress_TheSecondIsRefused(t *testing.T) {
	f := newE2EFixture(t)
	a := newRecoveryWorld(t, f, "acruqa")
	b := newRecoveryWorld(t, f, "acruqb")
	addr := freshAddress("unique")
	reqA := f.askEmailChange(t, a.execTok, addr)
	reqB := f.askEmailChange(t, b.execTok, addr)
	approve := func(ctx context.Context, id, tok string) (httpResp, error) {
		return f.tryDo(ctx, http.MethodPost, "/api/v1/email-change-requests/"+id+"/approve", tok, nil, nil)
	}
	ra, rb := f.raceTwo(t,
		func(ctx context.Context) (httpResp, error) { return approve(ctx, reqA.ID, a.owner.AccessToken) },
		func(ctx context.Context) (httpResp, error) { return approve(ctx, reqB.ID, b.owner.AccessToken) })
	// The two retryable answers (nothing was changed) are retried once, as a client does.
	retry := func(r httpResp, id, tok string) httpResp {
		if code := decodeErrorCode(t, r.body); r.status == http.StatusConflict &&
			(code == ports.ErrCodePersonMembershipsChanging || code == ports.ErrCodeWriteConflict) {
			again, err := approve(t.Context(), id, tok)
			if err != nil {
				t.Fatal(err)
			}
			return again
		}
		return r
	}
	ra, rb = retry(ra, reqA.ID, a.owner.AccessToken), retry(rb, reqB.ID, b.owner.AccessToken)
	won, lost, loserReq, loserTok := ra, rb, reqB.ID, b.execTok
	if ra.status != http.StatusOK {
		won, lost, loserReq, loserTok = rb, ra, reqA.ID, a.execTok
	}
	if won.status != http.StatusOK || lost.status != http.StatusConflict || decodeErrorCode(t, lost.body) != ports.ErrCodeEmailTaken {
		t.Fatalf("approvals: %d %s / %d %s, want one 200 and one 409 email_taken", ra.status, ra.body, rb.status, rb.body)
	}
	if state, _ := f.storedRequest(t, loserReq); state != "pending" {
		t.Fatalf("the refused request is %s, want still pending (its approver may deny it)", state)
	}
	var holders, members int
	f.asPlatform(t, func(tx pgx.Tx) error {
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM identity.persons WHERE email = $1`, addr).Scan(&holders); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM identity.tenant_memberships m JOIN identity.persons p ON p.id = m.person_id
			WHERE p.email = $1 AND m.id = ANY($2::uuid[])`, addr, []string{a.exec.membershipID, b.exec.membershipID}).Scan(&members)
	})
	if holders != 1 || members != 1 {
		t.Fatalf("persons with the address: %d, memberships moved to them: %d; want 1 and 1", holders, members)
	}
	// Fix round 2 (refuse early): asking again for the address, now current in the winner's company,
	// is refused at creation.
	f.wantForbidden(t, "a new request for an address current elsewhere", f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests", loserTok,
		ports.CreateEmailChangeRequestRequest{NewEmail: addr, Reason: "Again"}), http.StatusConflict, ports.ErrCodeEmailTaken)
}

func TestE2E_AccountRecovery_ResetBudgetLockoutAndNoPasswordInTheOutbox(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrbudget")
	stream := runEmailChangeNotices(t, f)

	// A locked-out member signs in with the temporary password: the reset clears the lockout.
	f.failedLogins(t, w.exec.email, 10)
	if s := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: w.exec.email, Password: w.exec.password, DeviceLabel: "e2e"}).status; s != http.StatusLocked {
		t.Fatalf("after ten wrong passwords: %d, want 423", s)
	}
	path := "/api/v1/users/" + w.exec.membershipID + "/password-resets"
	r := f.authedJSON(t, http.MethodPost, path, w.adminTok, nil)
	f.wantStatus(t, "reset a locked member", r, http.StatusCreated)
	temps := []string{decodeInto[ports.TemporaryPasswordResponse](t, r.body).TemporaryPassword}
	if lr := f.rawLogin(t, w.exec.email, temps[0]); !lr.MustChangePassword {
		t.Fatal("the temporary password must be changed at the next sign-in")
	}

	// The budget per acting admin (the default burst): the reset past it is 429 with Retry-After.
	for range config.Defaults().RateLimit.AdminPasswordReset.Burst - 1 {
		r := f.authedJSON(t, http.MethodPost, path, w.adminTok, nil)
		f.wantStatus(t, "a reset within the budget", r, http.StatusCreated)
		temps = append(temps, decodeInto[ports.TemporaryPasswordResponse](t, r.body).TemporaryPassword)
	}
	over := f.authedJSON(t, http.MethodPost, path, w.adminTok, nil)
	f.wantForbidden(t, "a reset over the budget", over, http.StatusTooManyRequests, ports.ErrCodeRateLimited)
	if over.header.Get("Retry-After") == "" {
		t.Fatal("a 429 without Retry-After")
	}

	// Re-review 3 N5: a reactivation spends the same budget, through the production wiring: the
	// admin who spent it on resets is refused a reactivation (429, Retry-After), nothing issued.
	f.wantStatus(t, "deactivate exec2", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+w.exec2.membershipID+"/departures", w.adminTok,
		ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)
	react := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+w.exec2.membershipID+"/reactivate", w.adminTok, nil)
	f.wantForbidden(t, "a reactivation over the reset budget", react, http.StatusTooManyRequests, ports.ErrCodeRateLimited)
	if react.header.Get("Retry-After") == "" {
		t.Fatal("a reactivation's 429 without Retry-After")
	}
	if u := f.getUser(t, w.adminTok, w.exec2.membershipID); u.Status != "left" {
		t.Fatalf("the member after the refused reactivation: %q, want left", u.Status)
	}

	// Nothing the resets wrote to the outbox (the audit) carries a temporary password: every
	// Identity event the forwarder relays is read once all five reset events have arrived.
	resetsOf := func() int {
		n := 0
		for _, e := range stream.bodies() {
			if strings.Contains(e, `"person_id":"`+w.exec.personID+`"`) && strings.Contains(e, `"reset_by"`) {
				n++
			}
		}
		return n
	}
	waitFor(t, "the five reset events are relayed", func() bool { return resetsOf() == len(temps) })
	for _, e := range stream.bodies() {
		for _, temp := range temps {
			if strings.Contains(e, temp) {
				t.Fatalf("an Identity event carries a temporary password: %s", e)
			}
		}
	}
}

func TestE2E_AccountRecovery_HomeCountsTheDecidableRequests(t *testing.T) {
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrhome")
	req := f.askEmailChange(t, w.execTok, freshAddress("home"))
	type summary struct {
		Widgets struct {
			Approvals *struct {
				Count int64 `json:"count"`
				Items []struct {
					ID   string `json:"id"`
					Kind string `json:"kind"`
				} `json:"items"`
			} `json:"approvals"`
		} `json:"widgets"`
	}
	read := func(tok string) summary {
		t.Helper()
		st, body := f.homeSummary(t, tok, "owner")
		if st != http.StatusOK {
			t.Fatalf("home: %d %s", st, body)
		}
		return decodeInto[summary](t, body)
	}
	s := read(w.adminTok)
	if s.Widgets.Approvals == nil || s.Widgets.Approvals.Count != 1 || len(s.Widgets.Approvals.Items) != 1 ||
		s.Widgets.Approvals.Items[0].ID != req.ID || s.Widgets.Approvals.Items[0].Kind != "email_change" {
		t.Fatalf("the Administrator's approvals: %+v", s.Widgets.Approvals)
	}
	if a := read(w.hrTok).Widgets.Approvals; a != nil && a.Count != 0 {
		t.Fatalf("a Manager-tier holder of users.update counts %d email changes, want none", a.Count)
	}

	// The operator's platform stats count what needs staff, exactly the staff queue's
	// ?approver=platform (re-review 2 RR2-M5): the owner's request (staff's from the start) and a
	// company request whose requester has since become an owner (moved to staff on the role
	// change); never the executive's, which their company decides.
	promoted := f.askEmailChange(t, w.exec2Tok, freshAddress("promoted"))
	f.assignRole(t, w.owner.AccessToken, w.exec2.membershipID, f.roleIDByName(t, w.owner.AccessToken, role.SystemRoles.Tenant.CompanyOwner))
	own := f.askEmailChange(t, w.owner.AccessToken, freshAddress("ownerstat"))
	op := f.mintPlatformToken(t, "")
	queue := f.authedJSON(t, http.MethodGet, "/api/v1/platform/email-change-requests?approver=platform", op, nil)
	f.wantStatus(t, "the staff queue", queue, http.StatusOK)
	listed := []string{}
	for _, q := range decodeInto[ports.ListEmailChangeRequestsResponse](t, queue.body).Requests {
		listed = append(listed, q.ID)
	}
	if !slices.Contains(listed, promoted.ID) || !slices.Contains(listed, own.ID) || slices.Contains(listed, req.ID) {
		t.Fatalf("the staff's own queue %v, want the promoted requester's %s and the owner's %s, not the company's %s", listed, promoted.ID, own.ID, req.ID)
	}
	r := f.authedJSON(t, http.MethodGet, "/api/v1/platform/stats", op, nil)
	f.wantStatus(t, "platform stats", r, http.StatusOK)
	if got := decodeInto[ports.PlatformStatsResponse](t, r.body).EmailChangeRequestsPending; got != len(listed) || got != 2 {
		t.Fatalf("email_change_requests_pending = %d, want the staff queue's %d (2)", got, len(listed))
	}
}

// wantSwitchedOff asserts the 403 membership_switched_off of a right password of a person
// switched off and Active nowhere (review M7).
func (f e2eFixture) wantSwitchedOff(t *testing.T, what, addr, password string) {
	t.Helper()
	f.wantForbidden(t, what, f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: addr, Password: password, DeviceLabel: "e2e"}),
		http.StatusForbidden, ports.ErrCodeMembershipSwitchedOff)
}

// wantSignInRefused asserts the generic 401 for a sign-in with password.
func (f e2eFixture) wantSignInRefused(t *testing.T, what, addr, password string) {
	t.Helper()
	f.wantForbidden(t, what, f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: addr, Password: password, DeviceLabel: "e2e"}),
		http.StatusUnauthorized, ports.ErrCodeInvalidCredentials)
}

// wantMustChange asserts that password signs in and must be changed.
func (f e2eFixture) wantMustChange(t *testing.T, what, addr, password string) {
	t.Helper()
	if !f.rawLogin(t, addr, password).MustChangePassword {
		t.Fatalf("%s signs in without must_change_password", what)
	}
}

// Re-review RR-C1 (ACR-C2's cause), OOS-1 and RR-M4: a returning person's credential is the
// joining company's, whatever they held before. Company B's admin resets P, signs in as P
// with the temporary password and sets a password of their own choosing, then deactivates P;
// company C adds P with an initial password. B's password and the voided temporary one are
// refused alike (the generic 401, never the 403 temporary_password_expired that told the
// ex-admin the person was back); C's initial password signs in and must be changed. The same
// for an initial password never used, and for a company registered with P as its owner.
func TestE2E_AccountRecovery_AReturningPersonSignsInOnlyWithTheJoiningCompanysPassword(t *testing.T) {
	f := newE2EFixture(t)
	b := f.registerAndLogin(t, "acrleave")
	c := f.registerAndLogin(t, "acrjoin")
	deactivate := func(m createdMember) {
		t.Helper()
		f.wantStatus(t, "B deactivates the member", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/departures", b.AccessToken,
			ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)
	}
	join := func(m createdMember, initial string) {
		t.Helper()
		f.wantStatus(t, "C adds the person", f.authedJSON(t, http.MethodPost, "/api/v1/users", c.AccessToken,
			ports.CreateUserRequest{Email: m.email, Password: initial, FirstName: "Returning", LastName: "Member"}), http.StatusCreated)
	}
	passwordOf := func(kind string) string { return kind + "-Pass-2026!" + ids.NewV7().String()[24:] }

	// The full ACR-C2 scenario: a reset redeemed by the admin, then a password the admin chose.
	p := f.createMember(t, b, "redeemed")
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+p.membershipID+"/password-resets", b.AccessToken, nil)
	f.wantStatus(t, "B resets P", r, http.StatusCreated)
	temp := decodeInto[ports.TemporaryPasswordResponse](t, r.body).TemporaryPassword
	f.wantMustChange(t, "the temporary password", p.email, temp)
	adminChosen := passwordOf("Admin-Chosen")
	f.wantStatus(t, "B's admin completes the forced change", f.authedJSON(t, http.MethodPost, "/api/v1/auth/change-password",
		f.rawLogin(t, p.email, temp).AccessToken, ports.ChangePasswordRequest{CurrentPassword: temp, NewPassword: adminChosen}), http.StatusNoContent)
	if f.rawLogin(t, p.email, adminChosen).MustChangePassword {
		t.Fatal("the admin-chosen password is an ordinary one before the person leaves")
	}
	deactivate(p)
	initial := passwordOf("Joining")
	join(p, initial)
	f.wantSignInRefused(t, "B's admin-chosen password at C", p.email, adminChosen)
	f.wantSignInRefused(t, "the voided temporary password at C", p.email, temp)
	f.wantMustChange(t, "C's initial password", p.email, initial)

	// An initial password B's admin typed and the member never used.
	q := f.createMember(t, b, "unused")
	deactivate(q)
	unusedInitial := passwordOf("Joining")
	join(q, unusedInitial)
	f.wantSignInRefused(t, "B's never-used initial password at C", q.email, q.password)
	f.wantMustChange(t, "C's initial password", q.email, unusedInitial)

	// A company registered with a returning person as its owner (OOS-1).
	o := f.createMember(t, b, "founder")
	deactivate(o)
	slugVO, err := slug.New("acrfounded-" + ids.NewV7().String()[28:])
	if err != nil {
		t.Fatal(err)
	}
	addr, err := email.New(o.email)
	if err != nil {
		t.Fatal(err)
	}
	onboarding := passwordOf("Onboarding")
	if _, err := f.app.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: slugVO, LegalName: "Founded Pharma Pvt Ltd", DisplayName: "Founded",
		AdminEmail: addr, AdminPassword: onboarding, AdminFirstName: "Founding", AdminLastName: "Owner",
	}); err != nil {
		t.Fatalf("register a company owned by a returning person: %v", err)
	}
	f.wantSignInRefused(t, "B's initial password at the new company", o.email, o.password)
	f.wantMustChange(t, "the onboarding password", o.email, onboarding)
}

// Re-review RR-M5: a temporary password past its lifetime (24 h by default) answers 403
// temporary_password_expired over HTTP, so the mapping cannot regress to 401 or 500 unnoticed.
func TestE2E_AccountRecovery_AnExpiredTemporaryPasswordIsRefusedWith403(t *testing.T) {
	clock := newGraceClock()
	f := newE2EFixtureAt(t, clock.now)
	owner := f.registerAndLogin(t, "acrexpiry")
	m := f.createMember(t, owner, "expiring")
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/password-resets", owner.AccessToken, nil)
	f.wantStatus(t, "reset", r, http.StatusCreated)
	temp := decodeInto[ports.TemporaryPasswordResponse](t, r.body).TemporaryPassword
	clock.advance(25 * time.Hour)
	expired := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.email, Password: temp, DeviceLabel: "e2e"})
	if expired.status != http.StatusForbidden || decodeErrorCode(t, expired.body) != ports.ErrCodeTemporaryPasswordExpired {
		t.Fatalf("an expired temporary password: %d %s, want 403 temporary_password_expired", expired.status, expired.body)
	}
	f.wantSignInRefused(t, "a wrong password past the lifetime", m.email, "Wrong-Pass-2026!not-it")
}
