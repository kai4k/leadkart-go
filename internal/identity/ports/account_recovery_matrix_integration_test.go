//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; every request carries t.Context(), the two races join
// their goroutines before the test reads anything, and the polls are bounded by waitFor (15s).
//
// arch-test:no-synctest — HTTP round trips and Postgres; the races are real concurrency, and
// the notices travel command -> outbox -> forwarder -> router -> subscriber.

package ports_test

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

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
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
func runEmailChangeNotices(t *testing.T, f hosttest.HTTPFixture) *identityStream {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	log := hosttest.SilentLogger()
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(f.Pool, tx), time.Now,
		func() notification.ID { return notification.ID(uuid.NewString()) })
	sub := notificationssubscribers.NewEmailChangeSubscriber(create, bridges.NewEmailChangeApprovers(tx), log)
	stack := hosttest.PolicyStack{Pool: f.Pool, Tx: tx, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.Pubsub.Close() })
	stream := &identityStream{}
	msgs, err := stack.Pubsub.Subscribe(t.Context(), "identity.events")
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
	stack.RunRouter(t, notificationssubscribers.Handlers(nil, nil, nil, nil, nil, nil, nil, nil, sub))
	forwarder, err := messaging.NewOutboxForwarder(f.Pool, stack.Pubsub, watermill.NewSlogLogger(log))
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

func TestHTTP_AccountRecovery_WhoMayChangeAMembersSignIn(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrwho")
	reset := func(id string) string { return "/api/v1/users/" + id + "/password-resets" }
	edit := func(id string) string { return "/api/v1/users/" + id + "/email" }
	body := ports.ChangeUserEmailRequest{Email: hosttest.FreshAddress("never")}

	for _, c := range []struct {
		what, tok, method, path string
		body                    any
		status                  int
		code                    string
	}{
		{"a Manager-tier holder of users.update resets", w.HrTok, http.MethodPost, reset(w.Exec.MembershipID), nil, http.StatusForbidden, ports.ErrCodeAdminTierRequired},
		{"a Manager-tier holder of users.update re-addresses", w.HrTok, http.MethodPut, edit(w.Exec.MembershipID), body, http.StatusForbidden, ports.ErrCodeAdminTierRequired},
		{"an Administrator resets a peer Administrator", w.AdminTok, http.MethodPost, reset(w.Admin2.MembershipID), nil, http.StatusForbidden, ports.ErrCodeInsufficientRank},
		{"an Administrator re-addresses a peer Administrator", w.AdminTok, http.MethodPut, edit(w.Admin2.MembershipID), body, http.StatusForbidden, ports.ErrCodeInsufficientRank},
		{"an executive resets upward", w.ExecTok, http.MethodPost, reset(w.Admin.MembershipID), nil, http.StatusForbidden, ports.ErrCodeForbidden},
		{"an executive re-addresses upward", w.ExecTok, http.MethodPut, edit(w.Admin.MembershipID), body, http.StatusForbidden, ports.ErrCodeForbidden},
		{"an Administrator resets the owner", w.AdminTok, http.MethodPost, reset(w.Owner.MembershipID), nil, http.StatusForbidden, ports.ErrCodeStaffAuthorityRequired},
		{"an Administrator re-addresses the owner", w.AdminTok, http.MethodPut, edit(w.Owner.MembershipID), body, http.StatusForbidden, ports.ErrCodeStaffAuthorityRequired},
		{"the owner re-addresses themself", w.Owner.AccessToken, http.MethodPut, edit(w.Owner.MembershipID), body, http.StatusForbidden, ports.ErrCodeSelfModificationForbidden},
	} {
		f.WantForbidden(t, c.what, f.AuthedJSON(t, c.method, c.path, c.tok, c.body), c.status, c.code)
	}

	// The Administrator tier does reset and re-address a member below it.
	f.WantStatus(t, "an Administrator resets an executive", f.AuthedJSON(t, http.MethodPost, reset(w.Exec.MembershipID), w.AdminTok, nil), http.StatusCreated)
	f.WantStatus(t, "an Administrator re-addresses an executive",
		f.AuthedJSON(t, http.MethodPut, edit(w.Exec2.MembershipID), w.AdminTok, ports.ChangeUserEmailRequest{Email: hosttest.FreshAddress("moved")}), http.StatusOK)

	// A leaver's sign-in is nobody's in the company: 409 user_inactive on both.
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.Hr.MembershipID+"/departures", w.Owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	f.WantForbidden(t, "a reset of a leaver", f.AuthedJSON(t, http.MethodPost, reset(w.Hr.MembershipID), w.AdminTok, nil), http.StatusConflict, ports.ErrCodeUserInactive)
	f.WantForbidden(t, "an edit of a leaver", f.AuthedJSON(t, http.MethodPut, edit(w.Hr.MembershipID), w.AdminTok, body), http.StatusConflict, ports.ErrCodeUserInactive)
}

func TestHTTP_AccountRecovery_ForeignScopeAndPlatformRoutesAreRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrscope")
	req := f.AskEmailChange(t, w.ExecTok, hosttest.FreshAddress("scoped"))
	op := f.MintPlatformToken(t, "")
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/api/v1/users/" + w.Exec.MembershipID + "/password-resets", nil},
		{http.MethodPut, "/api/v1/users/" + w.Exec.MembershipID + "/email", ports.ChangeUserEmailRequest{Email: hosttest.FreshAddress("scoped")}},
		{http.MethodPost, "/api/v1/email-change-requests", ports.CreateEmailChangeRequestRequest{NewEmail: hosttest.FreshAddress("scoped"), Reason: "scoped"}},
		{http.MethodGet, "/api/v1/email-change-requests", nil},
		{http.MethodGet, "/api/v1/email-change-requests/" + req.ID, nil},
		{http.MethodPost, "/api/v1/email-change-requests/" + req.ID + "/approve", nil},
		{http.MethodPost, "/api/v1/email-change-requests/" + req.ID + "/deny", ports.DenyEmailChangeRequestRequest{DecisionReason: "no"}},
		{http.MethodPost, "/api/v1/email-change-requests/" + req.ID + "/cancel", nil},
	} {
		r := f.DoWithHeaders(t, rt.method, rt.path, op, rt.body, hosttest.ScopeHdr(w.Owner.TenantID))
		if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_not_supported" {
			t.Errorf("%s %s under a foreign X-Tenant-Id: %d %s, want 403 tenant_scope_not_supported", rt.method, rt.path, r.Status, r.Body)
		}
	}

	p := permission.IdentityPermissions
	noManage := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView}, false)
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/platform/email-change-requests", nil},
		{http.MethodGet, "/api/v1/platform/email-change-requests/" + req.ID, nil},
		{http.MethodPost, "/api/v1/platform/email-change-requests/" + req.ID + "/approve", nil},
		{http.MethodPost, "/api/v1/platform/email-change-requests/" + req.ID + "/deny", ports.DenyEmailChangeRequestRequest{DecisionReason: "no"}},
		{http.MethodPost, "/api/v1/platform/persons/" + w.Exec.PersonID + "/password-resets", nil},
		{http.MethodPut, "/api/v1/platform/persons/" + w.Exec.PersonID + "/email", ports.ChangeUserEmailRequest{Email: hosttest.FreshAddress("plat")}},
	} {
		for who, tok := range map[string]string{"the company owner": w.Owner.AccessToken, "an operator without platform.users.manage": noManage} {
			if r := f.AuthedJSON(t, rt.method, rt.path, tok, rt.body); r.Status != http.StatusForbidden {
				t.Errorf("%s on %s %s: %d %s, want 403", who, rt.method, rt.path, r.Status, r.Body)
			}
		}
	}
	if state, _ := f.StoredRequest(t, req.ID); state != "pending" {
		t.Fatalf("the refused calls changed the request: %s", state)
	}
}

func TestHTTP_AccountRecovery_ANonDeciderLearnsNothingAboutARequest(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrhide")
	other := f.RegisterAndLogin(t, "acrother")
	req := f.AskEmailChange(t, w.ExecTok, hosttest.FreshAddress("hidden"))
	base := "/api/v1/email-change-requests/" + req.ID

	notFound := func(what, method, path, tok string, body any) {
		t.Helper()
		f.WantForbidden(t, what, f.AuthedJSON(t, method, path, tok, body), http.StatusNotFound, ports.ErrCodeEmailChangeRequestNotFound)
	}
	deny := ports.DenyEmailChangeRequestRequest{DecisionReason: "no"}
	for _, verb := range []struct {
		method, suffix string
		body           any
	}{{http.MethodGet, "", nil}, {http.MethodPost, "/approve", nil}, {http.MethodPost, "/deny", deny}, {http.MethodPost, "/cancel", nil}} {
		notFound("another company's owner "+verb.method+verb.suffix, verb.method, base+verb.suffix, other.AccessToken, verb.body)
	}
	notFound("a peer reads it", http.MethodGet, base, w.Exec2Tok, nil)
	notFound("a peer withdraws it", http.MethodPost, base+"/cancel", w.Exec2Tok, nil)
	notFound("a Manager-tier holder of users.update reads it", http.MethodGet, base, w.HrTok, nil)
	notFound("a Manager-tier holder of users.update approves it", http.MethodPost, base+"/approve", w.HrTok, nil)
	f.WantForbidden(t, "the requester approves their own", f.AuthedJSON(t, http.MethodPost, base+"/approve", w.ExecTok, nil),
		http.StatusForbidden, ports.ErrCodeSelfModificationForbidden)

	// The Administrator reads and denies it; the company decided.
	f.WantStatus(t, "the Administrator reads it", f.AuthedJSON(t, http.MethodGet, base, w.AdminTok, nil), http.StatusOK)
	r := f.AuthedJSON(t, http.MethodPost, base+"/deny", w.AdminTok, ports.DenyEmailChangeRequestRequest{DecisionReason: "Use the company domain"})
	f.WantStatus(t, "the Administrator denies", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body); got.State != "denied" || got.DecidedByMembershipID != w.Admin.MembershipID || got.DecidedByStaff {
		t.Fatalf("denied %+v", got)
	}
	// A decided request: still 404 to a non-decider, 409 to a decider.
	notFound("a Manager-tier holder on a decided request", http.MethodPost, base+"/approve", w.HrTok, nil)
	f.WantForbidden(t, "a second decision", f.AuthedJSON(t, http.MethodPost, base+"/approve", w.AdminTok, nil),
		http.StatusConflict, ports.ErrCodeEmailChangeRequestNotPending)
}

func TestHTTP_AccountRecovery_SupersedeLeaverAndPendingElsewhere(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrlife")

	// A second request of the caller in the company supersedes the first.
	first := f.AskEmailChange(t, w.ExecTok, hosttest.FreshAddress("first"))
	second := f.AskEmailChange(t, w.ExecTok, hosttest.FreshAddress("second"))
	if state, cause := f.StoredRequest(t, first.ID); state != "cancelled" || cause != "superseded" {
		t.Fatalf("the first request: %s %s, want cancelled superseded", state, cause)
	}
	if state, _ := f.StoredRequest(t, second.ID); state != "pending" {
		t.Fatalf("the second request: %s, want pending", state)
	}

	// A leaver's pending request is cancelled with the deactivation.
	leaving := f.AskEmailChange(t, w.Exec2Tok, hosttest.FreshAddress("leaving"))
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.Exec2.MembershipID+"/departures", w.Owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	if state, cause := f.StoredRequest(t, leaving.ID); state != "cancelled" || cause != "requester_left" {
		t.Fatalf("the leaver's request: %s %s, want cancelled requester_left", state, cause)
	}

	// A person with a pending request in a company they left (a row no route can leave behind
	// now: seeded) cannot open a second one where they are active: 409 email_change_pending.
	other := f.RegisterAndLogin(t, "acrprev")
	mover := f.CreateMember(t, other, "mover")
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+mover.MembershipID+"/departures", other.AccessToken, ports.MarkUserLeftRequest{Reason: "moved"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate the mover: %d %s", r.Status, r.Body)
	}
	identitytest.MustAsPlatform(t.Context(), t, f.Pool, func(ctx context.Context, q *db.Queries) error {
		return q.InsertEmailChangeRequest(ctx, db.InsertEmailChangeRequestParams{
			ID: identitytest.UUID(t, ids.NewV7().String()), TenantID: identitytest.UUID(t, other.TenantID),
			CreatedByMembershipID: identitytest.UUID(t, mover.MembershipID), PersonID: identitytest.UUID(t, mover.PersonID),
			CurrentEmail: mover.Email, NewEmail: hosttest.FreshAddress("stale"), Reason: "seeded", Approver: "company",
			CreatedAt: pgconv.PgRequiredTimestamp(time.Now()),
		})
	})
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", w.Owner.AccessToken,
		ports.CreateUserRequest{Email: mover.Email, Password: mover.Password, FirstName: "mover", LastName: "Member"}); r.Status != http.StatusCreated {
		t.Fatalf("the mover joins: %d %s", r.Status, r.Body)
	}
	moverTok := f.LoginToken(t, mover.Email, mover.Password)
	f.WantForbidden(t, "a request while one is pending elsewhere", f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", moverTok,
		ports.CreateEmailChangeRequestRequest{NewEmail: hosttest.FreshAddress("mover"), Reason: "New address"}), http.StatusConflict, ports.ErrCodeEmailChangePending)
}

func TestHTTP_AccountRecovery_StaffDecisions(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrstaff")
	runEmailChangeNotices(t, f)
	op := f.MintPlatformToken(t, "")

	// A new request tells its deciders (the Administrator tier above the requester), and only them.
	before := f.LoginPair(t, w.Exec.Email, w.Exec.Password)
	addr := hosttest.FreshAddress("staffed")
	req := f.AskEmailChange(t, before.AccessToken, addr)
	asked := func(tok string) int { return len(hosttest.NoticesOf(t, f, tok, "approval_requested")) }
	hosttest.WaitFor(t, "the Administrator is asked", func() bool { return asked(w.AdminTok) == 1 })
	hosttest.WaitFor(t, "the owner is asked", func() bool { return asked(w.Owner.AccessToken) == 1 })
	if n := hosttest.NoticesOf(t, f, w.AdminTok, "approval_requested")[0]; n.DeepLink != "/approvals/queue/email-changes/"+req.ID {
		t.Fatalf("the Administrator's notice %+v", n)
	}
	if n := asked(w.HrTok) + asked(w.Exec2Tok); n != 0 {
		t.Fatalf("%d notices to members who may not decide the request", n)
	}

	// Staff approve it: the email changes, every session ends, the requester is told.
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/email-change-requests/"+req.ID+"/approve", op, nil)
	f.WantStatus(t, "staff approve", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body); got.State != "approved" || !got.DecidedByStaff || got.DecidedByMembershipID != "" {
		t.Fatalf("approved %+v", got)
	}
	if s := f.RefreshStatus(t, before.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("refresh after the staff approval: %d, want 401", s)
	}
	f.EvictStamp(t, w.Exec.PersonID)
	execTok := f.LoginToken(t, addr, w.Exec.Password)
	hosttest.WaitFor(t, "the requester is told", func() bool { return len(hosttest.NoticesOf(t, f, execTok, "email_change")) == 1 })

	// A staff edit cancels the person's pending request, whatever the company.
	pending := f.AskEmailChange(t, w.Exec2Tok, hosttest.FreshAddress("pending"))
	f.WantStatus(t, "staff edit", f.AuthedJSON(t, http.MethodPut, "/api/v1/platform/persons/"+w.Exec2.PersonID+"/email", op,
		ports.ChangeUserEmailRequest{Email: hosttest.FreshAddress("edited")}), http.StatusOK)
	if state, cause := f.StoredRequest(t, pending.ID); state != "cancelled" || cause != "email_changed" {
		t.Fatalf("the pending request after a staff edit: %s %s, want cancelled email_changed", state, cause)
	}

	// Staff never decide their own request.
	own := f.AskEmailChange(t, w.Owner.AccessToken, hosttest.FreshAddress("own"))
	f.WantForbidden(t, "staff decide their own request", f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/email-change-requests/"+own.ID+"/approve",
		f.StaffTokenOf(t, w.Owner), nil), http.StatusForbidden, ports.ErrCodeSelfModificationForbidden)

	// Another staff member's request is a super user's only.
	plat := f.RegisterPlatformTenant(t)
	staffer := f.CreateMember(t, plat, "staffer")
	stafferTok := f.LoginToken(t, staffer.Email, staffer.Password)
	staffReq := f.AskEmailChange(t, stafferTok, hosttest.FreshAddress("staffer"))
	colleague := f.CreateMember(t, plat, "colleague")
	f.LoginToken(t, colleague.Email, colleague.Password) // a session for the minted token
	p := permission.IdentityPermissions
	colleagueTok := f.MintMemberToken(t, plat, colleague, p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage)
	f.WantForbidden(t, "an operator decides a staff member's request", f.AuthedJSON(t, http.MethodPost,
		"/api/v1/platform/email-change-requests/"+staffReq.ID+"/approve", colleagueTok, nil), http.StatusForbidden, ports.ErrCodeInsufficientRank)
	if state, _ := f.StoredRequest(t, staffReq.ID); state != "pending" {
		t.Fatalf("the staff member's request after the refusal: %s, want pending", state)
	}
}

// Re-review RR-M3, RR-M2 and RR-M5: a request staff decide travels command -> outbox ->
// forwarder -> router -> subscriber to the platform tenant's holders of platform.users.manage;
// in the platform tenant only a super user decides, so only super users are told. A staff
// member reads one request the way the queue lists it.
func TestHTTP_AccountRecovery_StaffAreToldOnlyOfTheRequestsTheyMayDecide(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	runEmailChangeNotices(t, f)
	p := permission.IdentityPermissions
	plat := f.RegisterPlatformTenant(t)
	super := f.AddSeededRoleMember(t, plat, "super", hosttest.SeededRole{Name: "Support Super", Level: 1, SuperAdmin: true,
		Perms: []string{p.Notifications.Inbox.Read}})
	desk := f.AddSeededRoleMember(t, plat, "desk", hosttest.SeededRole{Name: "Support Desk", Level: role.HierarchyLevelAdmin,
		Perms: []string{p.Platform.UsersView, p.Platform.UsersManage, p.Notifications.Inbox.Read}})
	staffer := f.AddSeededRoleMember(t, plat, "staffer", hosttest.SeededRole{Name: "Support Agent", Level: role.HierarchyLevelDefault,
		Perms: []string{p.Notifications.Inbox.Read}})
	superTok := f.LoginToken(t, super.Email, super.Password)
	deskTok := f.LoginToken(t, desk.Email, desk.Password)
	stafferTok := f.LoginToken(t, staffer.Email, staffer.Password)
	company := f.RegisterAndLogin(t, "acrnotice")

	// A company owner's request (staff decide it): every holder of platform.users.manage.
	ownerReq := f.AskEmailChange(t, company.AccessToken, hosttest.FreshAddress("owner"))
	// A staff member's request (their company's: the platform tenant's) and the platform
	// owner's (staff's): in the platform tenant, only the super users.
	stafferReq := f.AskEmailChange(t, stafferTok, hosttest.FreshAddress("staffer"))
	platOwnerReq := f.AskEmailChange(t, plat.AccessToken, hosttest.FreshAddress("platowner"))
	if ownerReq.Approver != "platform" || stafferReq.Approver != "company" || platOwnerReq.Approver != "platform" {
		t.Fatalf("approvers %s, %s, %s; want platform, company, platform", ownerReq.Approver, stafferReq.Approver, platOwnerReq.Approver)
	}
	asked := func(tok string) []string {
		links := []string{}
		for _, n := range hosttest.NoticesOf(t, f, tok, "approval_requested") {
			links = append(links, n.DeepLink)
		}
		slices.Sort(links)
		return links
	}
	staffLink := func(id string) string { return "/operator/email-change-requests/" + id }
	want := []string{staffLink(ownerReq.ID), "/approvals/queue/email-changes/" + stafferReq.ID, staffLink(platOwnerReq.ID)}
	slices.Sort(want)
	hosttest.WaitFor(t, "the super user is asked of all three", func() bool { return len(asked(superTok)) == len(want) })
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
	member := f.CreateMember(t, company, "acrpromoted")
	promoted := f.AskEmailChange(t, f.LoginToken(t, member.Email, member.Password), hosttest.FreshAddress("promoted"))
	if promoted.Approver != "company" {
		t.Fatalf("the member's request approver %s, want company", promoted.Approver)
	}
	f.AssignRole(t, company.AccessToken, member.MembershipID, f.RoleIDByName(t, company.AccessToken, role.SystemRoles.Tenant.CompanyOwner))
	wantDesk := []string{staffLink(ownerReq.ID), staffLink(promoted.ID)}
	slices.Sort(wantDesk)
	hosttest.WaitFor(t, "the desk is told of the promoted member's request", func() bool { return len(asked(deskTok)) == len(wantDesk) })
	if got := asked(deskTok); !slices.Equal(got, wantDesk) {
		t.Fatalf("the support desk's notices %v, want %v", got, wantDesk)
	}

	// The staff single read: the desk reads the request the notice links to.
	one := "/api/v1/platform/email-change-requests/"
	r := f.AuthedJSON(t, http.MethodGet, one+ownerReq.ID, deskTok, nil)
	f.WantStatus(t, "the staff read one request", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.EmailChangeRequestDto](t, r.Body); got.ID != ownerReq.ID || got.State != "pending" || got.NewEmail != ownerReq.NewEmail {
		t.Fatalf("the staff read %+v, want %+v", got, ownerReq)
	}
	f.WantForbidden(t, "an unknown request", f.AuthedJSON(t, http.MethodGet, one+ids.NewV7().String(), deskTok, nil),
		http.StatusNotFound, ports.ErrCodeEmailChangeRequestNotFound)
	f.WantForbidden(t, "a malformed id", f.AuthedJSON(t, http.MethodGet, one+"not-a-uuid", deskTok, nil),
		http.StatusBadRequest, ports.ErrCodeInvalidEmailChangeRequestID)
}

func TestHTTP_AccountRecovery_AnAddressTakenBeforeTheApprovalKeepsTheRequestPending(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrtaken")
	addr := hosttest.FreshAddress("contested")
	req := f.AskEmailChange(t, w.ExecTok, addr)
	f.WantStatus(t, "another member takes the address", f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+w.Exec2.MembershipID+"/email", w.AdminTok,
		ports.ChangeUserEmailRequest{Email: addr}), http.StatusOK)
	f.WantForbidden(t, "approve a taken address", f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", w.AdminTok, nil),
		http.StatusConflict, ports.ErrCodeEmailTaken)
	if state, _ := f.StoredRequest(t, req.ID); state != "pending" {
		t.Fatalf("the request after the refused approval: %s, want pending", state)
	}
	// An invalid request never answers email_taken (validated before the lookup, ACR-I1).
	f.WantForbidden(t, "an empty reason with a taken address", f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", w.HrTok,
		ports.CreateEmailChangeRequestRequest{NewEmail: addr, Reason: ""}), http.StatusUnprocessableEntity, ports.ErrCodeEmailChangeRequestInvalid)
}

func TestHTTP_AccountRecovery_ApproveRacingCancelDecidesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrrace")
	for round := range 3 {
		tok := w.ExecTok
		if round > 0 {
			f.EvictStamp(t, w.Exec.PersonID) // an approval ended the requester's sessions
			tok = f.LoginToken(t, w.Exec.Email, w.Exec.Password)
			w.ExecTok = tok
		}
		req := f.AskEmailChange(t, tok, hosttest.FreshAddress("race"))
		approve, cancel := f.RaceTwo(t,
			func(ctx context.Context) (hosttest.HttpResp, error) {
				return f.TryDo(ctx, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/approve", w.AdminTok, nil, nil)
			},
			func(ctx context.Context) (hosttest.HttpResp, error) {
				return f.TryDo(ctx, http.MethodPost, "/api/v1/email-change-requests/"+req.ID+"/cancel", tok, nil, nil)
			})
		state, _ := f.StoredRequest(t, req.ID)
		switch {
		case approve.Status == http.StatusOK && cancel.Status == http.StatusConflict:
			if state != "approved" {
				t.Fatalf("round %d: approval won but the row is %s", round, state)
			}
			w.Exec.Email = req.NewEmail
		case cancel.Status == http.StatusOK && approve.Status == http.StatusConflict:
			if state != "cancelled" {
				t.Fatalf("round %d: the withdrawal won but the row is %s", round, state)
			}
		default:
			t.Fatalf("round %d: approve %d %s, cancel %d %s: want exactly one 200 and one 409", round, approve.Status, approve.Body, cancel.Status, cancel.Body)
		}
	}
}

// Owner (b), 2026-12-10 (ADR 0079 amendment fix round 1, I3): when two companies approve the same
// new address for their members, the first moves its member to the new person and the second is
// refused 409 email_taken (the address's person is current in the first company); its request stays
// pending, and a new request for the address is refused at creation (fix round 2). Nothing ever
// makes two persons with the address.
func TestHTTP_AccountRecovery_TwoCompaniesApprovingOneAddress_TheSecondIsRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := hosttest.NewRecoveryWorld(t, f, "acruqa")
	b := hosttest.NewRecoveryWorld(t, f, "acruqb")
	addr := hosttest.FreshAddress("unique")
	reqA := f.AskEmailChange(t, a.ExecTok, addr)
	reqB := f.AskEmailChange(t, b.ExecTok, addr)
	approve := func(ctx context.Context, id, tok string) (hosttest.HttpResp, error) {
		return f.TryDo(ctx, http.MethodPost, "/api/v1/email-change-requests/"+id+"/approve", tok, nil, nil)
	}
	ra, rb := f.RaceTwo(t,
		func(ctx context.Context) (hosttest.HttpResp, error) {
			return approve(ctx, reqA.ID, a.Owner.AccessToken)
		},
		func(ctx context.Context) (hosttest.HttpResp, error) {
			return approve(ctx, reqB.ID, b.Owner.AccessToken)
		})
	// The two retryable answers (nothing was changed) are retried once, as a client does.
	retry := func(r hosttest.HttpResp, id, tok string) hosttest.HttpResp {
		if code := hosttest.DecodeErrorCode(t, r.Body); r.Status == http.StatusConflict &&
			(code == ports.ErrCodePersonMembershipsChanging || code == ports.ErrCodeWriteConflict) {
			again, err := approve(t.Context(), id, tok)
			if err != nil {
				t.Fatal(err)
			}
			return again
		}
		return r
	}
	ra, rb = retry(ra, reqA.ID, a.Owner.AccessToken), retry(rb, reqB.ID, b.Owner.AccessToken)
	won, lost, loserReq, loserTok := ra, rb, reqB.ID, b.ExecTok
	if ra.Status != http.StatusOK {
		won, lost, loserReq, loserTok = rb, ra, reqA.ID, a.ExecTok
	}
	if won.Status != http.StatusOK || lost.Status != http.StatusConflict || hosttest.DecodeErrorCode(t, lost.Body) != ports.ErrCodeEmailTaken {
		t.Fatalf("approvals: %d %s / %d %s, want one 200 and one 409 email_taken", ra.Status, ra.Body, rb.Status, rb.Body)
	}
	if state, _ := f.StoredRequest(t, loserReq); state != "pending" {
		t.Fatalf("the refused request is %s, want still pending (its approver may deny it)", state)
	}
	// identity.persons.email is unique, so finding the person is holding the address once.
	var holders, members int
	identitytest.MustAsPlatform(t.Context(), t, f.Pool, func(ctx context.Context, q *db.Queries) error {
		p, err := q.GetPersonByEmail(ctx, addr)
		if err != nil {
			return err
		}
		holders = 1
		for _, id := range []string{a.Exec.MembershipID, b.Exec.MembershipID} {
			m, err := q.GetMembershipByID(ctx, identitytest.UUID(t, id))
			if err != nil {
				return err
			}
			if m.PersonID == p.ID {
				members++
			}
		}
		return nil
	})
	if holders != 1 || members != 1 {
		t.Fatalf("persons with the address: %d, memberships moved to them: %d; want 1 and 1", holders, members)
	}
	// Fix round 2 (refuse early): asking again for the address, now current in the winner's company,
	// is refused at creation.
	f.WantForbidden(t, "a new request for an address current elsewhere", f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", loserTok,
		ports.CreateEmailChangeRequestRequest{NewEmail: addr, Reason: "Again"}), http.StatusConflict, ports.ErrCodeEmailTaken)
}

func TestHTTP_AccountRecovery_ResetBudgetLockoutAndNoPasswordInTheOutbox(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrbudget")
	stream := runEmailChangeNotices(t, f)

	// A locked-out member signs in with the temporary password: the reset clears the lockout.
	f.FailedLogins(t, w.Exec.Email, 10)
	if s := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: w.Exec.Email, Password: w.Exec.Password, DeviceLabel: "http"}).Status; s != http.StatusLocked {
		t.Fatalf("after ten wrong passwords: %d, want 423", s)
	}
	path := "/api/v1/users/" + w.Exec.MembershipID + "/password-resets"
	r := f.AuthedJSON(t, http.MethodPost, path, w.AdminTok, nil)
	f.WantStatus(t, "reset a locked member", r, http.StatusCreated)
	temps := []string{hosttest.DecodeInto[ports.TemporaryPasswordResponse](t, r.Body).TemporaryPassword}
	if lr := f.RawLogin(t, w.Exec.Email, temps[0]); !lr.MustChangePassword {
		t.Fatal("the temporary password must be changed at the next sign-in")
	}

	// The budget per acting admin (the default burst): the reset past it is 429 with Retry-After.
	for range config.Defaults().RateLimit.AdminPasswordReset.Burst - 1 {
		r := f.AuthedJSON(t, http.MethodPost, path, w.AdminTok, nil)
		f.WantStatus(t, "a reset within the budget", r, http.StatusCreated)
		temps = append(temps, hosttest.DecodeInto[ports.TemporaryPasswordResponse](t, r.Body).TemporaryPassword)
	}
	over := f.AuthedJSON(t, http.MethodPost, path, w.AdminTok, nil)
	f.WantForbidden(t, "a reset over the budget", over, http.StatusTooManyRequests, ports.ErrCodeRateLimited)
	if over.Header.Get("Retry-After") == "" {
		t.Fatal("a 429 without Retry-After")
	}

	// Re-review 3 N5: a reactivation spends the same budget, through the production wiring: the
	// admin who spent it on resets is refused a reactivation (429, Retry-After), nothing issued.
	f.WantStatus(t, "deactivate exec2", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.Exec2.MembershipID+"/departures", w.AdminTok,
		ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)
	react := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.Exec2.MembershipID+"/reactivate", w.AdminTok, nil)
	f.WantForbidden(t, "a reactivation over the reset budget", react, http.StatusTooManyRequests, ports.ErrCodeRateLimited)
	if react.Header.Get("Retry-After") == "" {
		t.Fatal("a reactivation's 429 without Retry-After")
	}
	if u := f.GetUser(t, w.AdminTok, w.Exec2.MembershipID); u.Status != "left" {
		t.Fatalf("the member after the refused reactivation: %q, want left", u.Status)
	}

	// Nothing the resets wrote to the outbox (the audit) carries a temporary password: every
	// Identity event the forwarder relays is read once all five reset events have arrived.
	resetsOf := func() int {
		n := 0
		for _, e := range stream.bodies() {
			if strings.Contains(e, `"person_id":"`+w.Exec.PersonID+`"`) && strings.Contains(e, `"reset_by"`) {
				n++
			}
		}
		return n
	}
	hosttest.WaitFor(t, "the five reset events are relayed", func() bool { return resetsOf() == len(temps) })
	for _, e := range stream.bodies() {
		for _, temp := range temps {
			if strings.Contains(e, temp) {
				t.Fatalf("an Identity event carries a temporary password: %s", e)
			}
		}
	}
}

func TestHTTP_AccountRecovery_HomeCountsTheDecidableRequests(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrhome")
	req := f.AskEmailChange(t, w.ExecTok, hosttest.FreshAddress("home"))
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
		st, body := f.HomeSummary(t, tok, "owner")
		if st != http.StatusOK {
			t.Fatalf("home: %d %s", st, body)
		}
		return hosttest.DecodeInto[summary](t, body)
	}
	s := read(w.AdminTok)
	if s.Widgets.Approvals == nil || s.Widgets.Approvals.Count != 1 || len(s.Widgets.Approvals.Items) != 1 ||
		s.Widgets.Approvals.Items[0].ID != req.ID || s.Widgets.Approvals.Items[0].Kind != "email_change" {
		t.Fatalf("the Administrator's approvals: %+v", s.Widgets.Approvals)
	}
	if a := read(w.HrTok).Widgets.Approvals; a != nil && a.Count != 0 {
		t.Fatalf("a Manager-tier holder of users.update counts %d email changes, want none", a.Count)
	}

	// The operator's platform stats count what needs staff, exactly the staff queue's
	// ?approver=platform (re-review 2 RR2-M5): the owner's request (staff's from the start) and a
	// company request whose requester has since become an owner (moved to staff on the role
	// change); never the executive's, which their company decides.
	promoted := f.AskEmailChange(t, w.Exec2Tok, hosttest.FreshAddress("promoted"))
	f.AssignRole(t, w.Owner.AccessToken, w.Exec2.MembershipID, f.RoleIDByName(t, w.Owner.AccessToken, role.SystemRoles.Tenant.CompanyOwner))
	own := f.AskEmailChange(t, w.Owner.AccessToken, hosttest.FreshAddress("ownerstat"))
	op := f.MintPlatformToken(t, "")
	queue := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/email-change-requests?approver=platform", op, nil)
	f.WantStatus(t, "the staff queue", queue, http.StatusOK)
	listed := []string{}
	for _, q := range hosttest.DecodeInto[ports.ListEmailChangeRequestsResponse](t, queue.Body).Requests {
		listed = append(listed, q.ID)
	}
	if !slices.Contains(listed, promoted.ID) || !slices.Contains(listed, own.ID) || slices.Contains(listed, req.ID) {
		t.Fatalf("the staff's own queue %v, want the promoted requester's %s and the owner's %s, not the company's %s", listed, promoted.ID, own.ID, req.ID)
	}
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/stats", op, nil)
	f.WantStatus(t, "platform stats", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.PlatformStatsResponse](t, r.Body).EmailChangeRequestsPending; got != len(listed) || got != 2 {
		t.Fatalf("email_change_requests_pending = %d, want the staff queue's %d (2)", got, len(listed))
	}
}

// Re-review RR-C1 (ACR-C2's cause), OOS-1 and RR-M4: a returning person's credential is the
// joining company's, whatever they held before. Company B's admin resets P, signs in as P
// with the temporary password and sets a password of their own choosing, then deactivates P;
// company C adds P with an initial password. B's password and the voided temporary one are
// refused alike (the generic 401, never the 403 temporary_password_expired that told the
// ex-admin the person was back); C's initial password signs in and must be changed. The same
// for an initial password never used, and for a company registered with P as its owner.
func TestHTTP_AccountRecovery_AReturningPersonSignsInOnlyWithTheJoiningCompanysPassword(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "acrleave")
	c := f.RegisterAndLogin(t, "acrjoin")
	deactivate := func(m hosttest.CreatedMember) {
		t.Helper()
		f.WantStatus(t, "B deactivates the member", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", b.AccessToken,
			ports.MarkUserLeftRequest{Reason: "left"}), http.StatusOK)
	}
	join := func(m hosttest.CreatedMember, initial string) {
		t.Helper()
		f.WantStatus(t, "C adds the person", f.AuthedJSON(t, http.MethodPost, "/api/v1/users", c.AccessToken,
			ports.CreateUserRequest{Email: m.Email, Password: initial, FirstName: "Returning", LastName: "Member"}), http.StatusCreated)
	}
	passwordOf := func(kind string) string { return kind + "-Pass-2026!" + ids.NewV7().String()[24:] }

	// The full ACR-C2 scenario: a reset redeemed by the admin, then a password the admin chose.
	p := f.CreateMember(t, b, "redeemed")
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+p.MembershipID+"/password-resets", b.AccessToken, nil)
	f.WantStatus(t, "B resets P", r, http.StatusCreated)
	temp := hosttest.DecodeInto[ports.TemporaryPasswordResponse](t, r.Body).TemporaryPassword
	f.WantMustChange(t, "the temporary password", p.Email, temp)
	adminChosen := passwordOf("Admin-Chosen")
	f.WantStatus(t, "B's admin completes the forced change", f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password",
		f.RawLogin(t, p.Email, temp).AccessToken, ports.ChangePasswordRequest{CurrentPassword: temp, NewPassword: adminChosen}), http.StatusNoContent)
	if f.RawLogin(t, p.Email, adminChosen).MustChangePassword {
		t.Fatal("the admin-chosen password is an ordinary one before the person leaves")
	}
	deactivate(p)
	initial := passwordOf("Joining")
	join(p, initial)
	f.WantSignInRefused(t, "B's admin-chosen password at C", p.Email, adminChosen)
	f.WantSignInRefused(t, "the voided temporary password at C", p.Email, temp)
	f.WantMustChange(t, "C's initial password", p.Email, initial)

	// An initial password B's admin typed and the member never used.
	q := f.CreateMember(t, b, "unused")
	deactivate(q)
	unusedInitial := passwordOf("Joining")
	join(q, unusedInitial)
	f.WantSignInRefused(t, "B's never-used initial password at C", q.Email, q.Password)
	f.WantMustChange(t, "C's initial password", q.Email, unusedInitial)

	// A company registered with a returning person as its owner (OOS-1).
	o := f.CreateMember(t, b, "founder")
	deactivate(o)
	slugVO, err := slug.New("acrfounded-" + ids.NewV7().String()[28:])
	if err != nil {
		t.Fatal(err)
	}
	addr, err := email.New(o.Email)
	if err != nil {
		t.Fatal(err)
	}
	onboarding := passwordOf("Onboarding")
	if _, err := f.App.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: slugVO, LegalName: "Founded Pharma Pvt Ltd", DisplayName: "Founded",
		AdminEmail: addr, AdminPassword: onboarding, AdminFirstName: "Founding", AdminLastName: "Owner",
	}); err != nil {
		t.Fatalf("register a company owned by a returning person: %v", err)
	}
	f.WantSignInRefused(t, "B's initial password at the new company", o.Email, o.Password)
	f.WantMustChange(t, "the onboarding password", o.Email, onboarding)
}

// Re-review RR-M5: a temporary password past its lifetime (24 h by default) answers 403
// temporary_password_expired over HTTP, so the mapping cannot regress to 401 or 500 unnoticed.
func TestHTTP_AccountRecovery_AnExpiredTemporaryPasswordIsRefusedWith403(t *testing.T) {
	t.Parallel()
	clock := hosttest.NewGraceClock()
	f := hosttest.NewHTTPFixtureAt(t, clock.Now)
	owner := f.RegisterAndLogin(t, "acrexpiry")
	m := f.CreateMember(t, owner, "expiring")
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/password-resets", owner.AccessToken, nil)
	f.WantStatus(t, "reset", r, http.StatusCreated)
	temp := hosttest.DecodeInto[ports.TemporaryPasswordResponse](t, r.Body).TemporaryPassword
	clock.Advance(25 * time.Hour)
	expired := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: temp, DeviceLabel: "http"})
	if expired.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, expired.Body) != ports.ErrCodeTemporaryPasswordExpired {
		t.Fatalf("an expired temporary password: %d %s, want 403 temporary_password_expired", expired.Status, expired.Body)
	}
	f.WantSignInRefused(t, "a wrong password past the lifetime", m.Email, "Wrong-Pass-2026!not-it")
}
