//go:build integration

// The module's component tests (ADR 0062): the application identity/service builds, its real routes,
// event subscribers and outbox on a real database, with the one neighbour (the saved-view lists)
// faked. One happy path per main journey; the rules are proven in domain and app, the SQL in adapters.

// arch-test:no-timeout-needed — every request and router runs on t.Context(); the waits are bounded.
// arch-test:no-synctest — the router and forwarder block on real Postgres, which synctest cannot fake.

package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/redis/go-redis/v9"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/service"
)

var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	// The host's registry seals the list specs before it serves (ADR 0089).
	for _, s := range ports.ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			panic(err)
		}
	}
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if code == 0 {
		if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
			fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
			code = 1
		}
	}
	os.Exit(code)
}

func TestComponent_OwnerSignsInChangesTheTemporaryPasswordAndSignsOut(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	c := s.company(t, "acme")

	first := s.login(t, c.email, c.password)
	if !first.MustChangePassword {
		t.Fatal("a freshly registered owner must change the temporary password")
	}
	password := c.password + "-changed"
	s.call(t, first.AccessToken, http.MethodPost, "/api/v1/auth/change-password",
		ports.ChangePasswordRequest{CurrentPassword: c.password, NewPassword: password}, http.StatusNoContent, nil)

	signedIn := s.login(t, c.email, password)
	var rotated ports.LoginResponse
	s.call(t, "", http.MethodPost, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: signedIn.RefreshToken}, http.StatusOK, &rotated)
	s.call(t, "", http.MethodPost, "/api/v1/auth/logout", ports.LogoutRequest{RefreshToken: rotated.RefreshToken}, http.StatusNoContent, nil)
	s.call(t, "", http.MethodPost, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: rotated.RefreshToken}, http.StatusUnauthorized, nil)
}

func TestComponent_MemberGetsARoleThenAsksForMoreAndLeaves(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	c := s.company(t, "globex")
	owner := s.signIn(t, c.email, c.password)

	password := c.password + "-member"
	var member ports.CreateUserResponse
	s.call(t, owner.AccessToken, http.MethodPost, "/api/v1/users", ports.CreateUserRequest{
		Email: "rep-" + c.email, Password: password, FirstName: "Ravi", LastName: "Kumar", ManagerID: c.membership,
	}, http.StatusCreated, &member)

	// A company never writes roles; it hands out the seeded ones.
	var roles ports.ListRolesResponse
	s.call(t, owner.AccessToken, http.MethodGet, "/api/v1/roles", nil, http.StatusOK, &roles)
	roleID := func(name string) string {
		for _, r := range roles.Roles {
			if r.Name == name {
				return r.ID
			}
		}
		t.Fatalf("no seeded role %q in %+v", name, roles.Roles)
		return ""
	}
	hr := roleID(role.SystemRoles.Tenant.HrExecutive)
	for _, id := range []string{roleID(role.SystemRoles.Tenant.OfficeExecutive), hr} {
		s.call(t, owner.AccessToken, http.MethodPost, "/api/v1/users/"+member.MembershipID+"/roles",
			ports.AssignUserRoleRequest{RoleID: id}, http.StatusOK, nil)
	}

	rep := s.signIn(t, "rep-"+c.email, password)
	s.call(t, rep.AccessToken, http.MethodGet, "/api/v1/users", nil, http.StatusOK, nil)

	// A role change rotates the member's stamp; the outbox and subscriber evict the cached one.
	s.call(t, owner.AccessToken, http.MethodDelete, "/api/v1/users/"+member.MembershipID+"/roles/"+hr, nil, http.StatusOK, nil)
	waitFor(t, "the member's token to go stale", func() bool {
		return s.status(t, rep.AccessToken, http.MethodGet, "/api/v1/auth/me/capabilities", nil) == http.StatusUnauthorized
	})
	s.call(t, "", http.MethodPost, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: rep.RefreshToken}, http.StatusOK, &rep)
	s.call(t, rep.AccessToken, http.MethodGet, "/api/v1/users", nil, http.StatusForbidden, nil)

	var asked ports.CreatePermissionRequestResponse
	s.call(t, rep.AccessToken, http.MethodPost, "/api/v1/permission-requests", ports.CreatePermissionRequestRequest{
		Permission: permission.IdentityPermissions.Users.View, DurationDays: 7, Reason: "covering for the manager",
	}, http.StatusCreated, &asked)
	s.call(t, owner.AccessToken, http.MethodPost, "/api/v1/permission-requests/"+asked.RequestID+"/approve",
		ports.ApprovePermissionRequestRequest{}, http.StatusOK, nil)
	waitFor(t, "the approval to stale the token", func() bool {
		return s.status(t, rep.AccessToken, http.MethodGet, "/api/v1/auth/me/capabilities", nil) == http.StatusUnauthorized
	})
	s.call(t, "", http.MethodPost, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: rep.RefreshToken}, http.StatusOK, &rep)
	s.call(t, rep.AccessToken, http.MethodGet, "/api/v1/users", nil, http.StatusOK, nil)

	s.call(t, owner.AccessToken, http.MethodPost, "/api/v1/users/"+member.MembershipID+"/departures",
		ports.MarkUserLeftRequest{Reason: "resigned"}, http.StatusOK, nil)
	waitFor(t, "the leaver's session to be revoked", func() bool {
		return s.status(t, "", http.MethodPost, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: rep.RefreshToken}) == http.StatusUnauthorized
	})
}

func TestComponent_TeamIsImportedAfterADryRun(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	c := s.company(t, "umbrella")
	owner := s.signIn(t, c.email, c.password)

	var roles ports.ListRolesResponse
	s.call(t, owner.AccessToken, http.MethodGet, "/api/v1/roles", nil, http.StatusOK, &roles)
	office := roles.Roles[slices.IndexFunc(roles.Roles, func(r ports.RoleDto) bool {
		return r.Name == role.SystemRoles.Tenant.OfficeExecutive
	})].ID
	importID := uuid.New()
	chunk := func(dryRun bool) bulkimport.Request[command.ImportMemberRow] {
		return bulkimport.Request[command.ImportMemberRow]{
			ImportID: importID, FileName: "team.csv", DryRun: dryRun, LastChunk: true,
			Rows: []command.ImportMemberRow{{FirstName: "Neha", LastName: "Shah", Email: "neha@umbrella.test", RoleIDs: []string{office}}},
		}
	}
	team := func() []ports.UserDto {
		var out ports.ListUsersResponse
		s.call(t, owner.AccessToken, http.MethodGet, "/api/v1/users?status=all", nil, http.StatusOK, &out) // imports land inactive
		return out.Users
	}
	s.call(t, owner.AccessToken, http.MethodPost, "/api/v1/users/bulk", chunk(true), http.StatusOK, nil)
	if got := team(); len(got) != 1 {
		t.Fatalf("after the dry run the team = %+v, want the owner alone", got)
	}
	s.call(t, owner.AccessToken, http.MethodPost, "/api/v1/users/bulk", chunk(false), http.StatusOK, nil, "X-Command-Id", uuid.NewString())
	if got := team(); len(got) != 2 {
		t.Fatalf("after the commit the team = %+v, want the imported member too", got)
	}
}

func TestComponent_StaffEnrolASecondFactorAtSignInAndStepUp(t *testing.T) {
	t.Parallel()
	s := newStack(t, func(d *service.Deps) { d.MfaRequired = true })
	c := s.company(t, tenancy.PlatformSlug) // a second factor is offered to LeadKart staff only
	identitytest.ClearMustChangePassword(t, s.pool, c.email)
	credentials := ports.LoginRequest{Email: c.email, Password: c.password}

	var challenge ports.MfaChallengeProblem
	s.call(t, "", http.MethodPost, "/api/v1/auth/login", credentials, http.StatusForbidden, &challenge)
	var secret ports.MfaSecretResponse
	h := s.call(t, "", http.MethodPost, "/api/v1/auth/login/mfa/enrolment", ports.MfaTokenRequest{MfaToken: challenge.MfaToken}, http.StatusOK, &secret)
	wantNoStore(t, "sign-in enrolment", h)
	var enrolled ports.MfaEnrolmentConfirmationResponse
	h = s.call(t, "", http.MethodPost, "/api/v1/auth/login/mfa/enrolment/confirmation",
		ports.MfaCodeRequest{MfaToken: challenge.MfaToken, Code: totpCode(t, secret.Secret, time.Now())}, http.StatusOK, &enrolled)
	wantNoStore(t, "sign-in confirmation", h)

	// The confirming code is spent, so the next sign-in takes the next time step's.
	s.call(t, "", http.MethodPost, "/api/v1/auth/login", credentials, http.StatusForbidden, &challenge)
	var in ports.LoginResponse
	h = s.call(t, "", http.MethodPost, "/api/v1/auth/login/mfa",
		ports.MfaCodeRequest{MfaToken: challenge.MfaToken, Code: totpCode(t, secret.Secret, time.Now().Add(30*time.Second))}, http.StatusOK, &in)
	wantNoStore(t, "sign-in second step", h)

	var stepped ports.StepUpResponse
	if len(enrolled.RecoveryCodes) == 0 {
		t.Fatal("enrolment returned no recovery codes")
	}
	h = s.call(t, in.AccessToken, http.MethodPost, "/api/v1/auth/step-up", ports.MfaCodeOnlyRequest{Code: enrolled.RecoveryCodes[0]}, http.StatusOK, &stepped)
	wantNoStore(t, "step-up", h)
	var codes ports.RecoveryCodesResponse
	h = s.call(t, stepped.AccessToken, http.MethodPost, "/api/v1/auth/me/mfa/recovery-codes", nil, http.StatusOK, &codes)
	wantNoStore(t, "recovery codes", h)

	// Replacing the factor from Security.
	h = s.call(t, stepped.AccessToken, http.MethodPost, "/api/v1/auth/me/mfa/enrolment", nil, http.StatusOK, &secret)
	wantNoStore(t, "replacement", h)
	h = s.call(t, stepped.AccessToken, http.MethodPost, "/api/v1/auth/me/mfa/enrolment/confirmation",
		ports.MfaCodeOnlyRequest{Code: totpCode(t, secret.Secret, time.Now())}, http.StatusOK, &codes)
	wantNoStore(t, "replacement confirmation", h)
}

func TestComponent_StaffActInACompanyThenSuspendIt(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	staffCo := s.company(t, tenancy.PlatformSlug)
	s.makeSuperAdmin(t, staffCo)
	customer := s.company(t, "hooli")
	customerOwner := s.signIn(t, customer.email, customer.password)
	staff := s.signIn(t, staffCo.email, staffCo.password)

	var session ports.CreateImpersonationSessionResponse
	s.call(t, staff.AccessToken, http.MethodPost, "/api/v1/platform/impersonation/sessions",
		ports.CreateImpersonationSessionRequest{TargetTenantID: customer.tenant, Reason: "support call about the team list"},
		http.StatusCreated, &session)
	var users ports.ListUsersResponse
	s.call(t, session.AccessToken, http.MethodGet, "/api/v1/users", nil, http.StatusOK, &users)
	if len(users.Users) != 1 || users.Users[0].MembershipID != customer.membership {
		t.Fatalf("users seen through impersonation = %+v, want the customer's owner", users.Users)
	}
	s.call(t, staff.AccessToken, http.MethodDelete, "/api/v1/platform/impersonation/sessions/"+session.SessionID, nil, http.StatusNoContent, nil)
	waitFor(t, "the ended session's token to be refused", func() bool {
		return s.status(t, session.AccessToken, http.MethodGet, "/api/v1/users", nil) == http.StatusUnauthorized
	})

	s.call(t, staff.AccessToken, http.MethodPost, "/api/v1/tenants/"+customer.tenant+"/suspend",
		ports.SuspendTenantRequest{Reason: "unpaid"}, http.StatusOK, nil)
	waitFor(t, "the suspended company's session to be revoked", func() bool {
		return s.status(t, "", http.MethodPost, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: customerOwner.RefreshToken}) == http.StatusUnauthorized
	})
}

// The captcha setting is wiring: with `off`, the default, every journey above signs in without one.
func TestComponent_ARequiredCaptchaGuardsSignIn(t *testing.T) {
	t.Parallel()
	s := newStack(t, func(d *service.Deps) {
		d.Config.Identity.SignInCaptcha = config.CaptchaRequired
		d.Config.Identity.CaptchaKey = "captcha-component-key-0123456789-abcdef"
	})
	c := s.company(t, "acme")
	var refused struct {
		Code string `json:"error"`
	}
	s.call(t, "", http.MethodPost, "/api/v1/auth/login", ports.LoginRequest{Email: c.email, Password: c.password},
		http.StatusUnprocessableEntity, &refused)
	if refused.Code != ports.ErrCodeCaptchaRequired {
		t.Fatalf("code = %q, want %q", refused.Code, ports.ErrCodeCaptchaRequired)
	}
}

// stack is the module as the host runs it, minus the host.
type stack struct {
	url  string
	pool *pgxpool.Pool
	w    service.Wiring
}

type company struct{ tenant, membership, email, password string }

func newStack(t *testing.T, opts ...func(*service.Deps)) stack {
	t.Helper()
	pool := sharedPG.Pool(t)
	log := slog.New(slog.DiscardHandler)
	redisStore := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: redisStore.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hybrid, err := cache.New(cache.Config{L1MaxItems: 1000, L2: cli, Logger: log})
	if err != nil {
		t.Fatalf("cache: %v", err)
	}
	t.Cleanup(hybrid.Close)
	box, err := adapters.NewMfaSecretBox([]adapters.MfaKey{{ID: "test", Secret: bytes.Repeat([]byte("k"), 32)}})
	if err != nil {
		t.Fatalf("mfa box: %v", err)
	}
	deps := service.Deps{
		Log: log, Pool: pool, Tx: pg.NewTransactor(pool), Now: time.Now, Cache: hybrid,
		Config: config.AppConfig{
			Env:     config.EnvTest,
			JWT:     config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"},
			Refresh: config.RefreshConfig{AbsoluteTTL: 14 * 24 * time.Hour},
		},
		SavedViewLists: func() (savedview.Lists, error) { return savedview.Lists{}, nil },
		LockoutKey:     bytes.Repeat([]byte("l"), 32),
		MfaBox:         box,
	}
	for _, o := range opts {
		o(&deps)
	}
	w, err := service.New(deps)
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	startSubscribers(t, pool, w)
	mux := http.NewServeMux()
	ports.AddRoutes(mux, log, w.App, w.Issuer, w.StampValidator)
	ports.AddBulkRoutes(mux, log, w.App, w.BulkImport, w.Issuer, w.StampValidator)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return stack{url: srv.URL, pool: pool, w: w}
}

// startSubscribers runs the outbox forwarder and the module's event handlers, as the host does.
func startSubscribers(t *testing.T, pool *pgxpool.Pool, w service.Wiring) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	wlog := watermill.NopLogger{}
	pubsub := gochannel.NewGoChannel(gochannel.Config{}, wlog)
	t.Cleanup(func() { _ = pubsub.Close() })
	forwarder, err := messaging.NewOutboxForwarder(pool, pubsub, wlog)
	if err != nil {
		t.Fatalf("forwarder: %v", err)
	}
	router, err := messaging.NewRouter(messaging.Deps{
		Subscriber: pubsub, Publisher: pubsub, Logger: log,
		IdempotencyInbox: messaging.NewIdempotentReceiver(pool),
		AuditWriter:      audit.NewWriter(pool, log, time.Now),
		DeadLetters:      messaging.NewDeadLetterWriter(pool, log, time.Now, nil),
		CloseTimeout:     2 * time.Second,
		Retry:            messaging.RetryConfig{MaxRetries: 1, InitialInterval: 10 * time.Millisecond, MaxInterval: 50 * time.Millisecond, Multiplier: 2},
	})
	if err != nil {
		t.Fatalf("router: %v", err)
	}
	processor, err := messaging.NewEventProcessor(router.RawRouter(), pubsub, wlog)
	if err != nil {
		t.Fatalf("event processor: %v", err)
	}
	for _, h := range subscribers.Handlers(w.Families, w.StampCache, log, time.Now) {
		if err := router.AddCqrsHandler(processor, h); err != nil {
			t.Fatalf("handler: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		if err := router.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("router: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = forwarder.Close()
		<-done
		<-done
	})
	select {
	case <-router.Running():
	case <-time.After(10 * time.Second):
		t.Fatal("router did not start")
	}
}

// company registers a company through the command, the path cmd/bootstrap uses.
func (s stack) company(t *testing.T, name string) company {
	t.Helper()
	sl, err := slug.New(name)
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	addr, err := email.New("owner@" + name + ".test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	password := "Correct-Horse-Battery-9!" + name
	out, err := s.w.App.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: sl, LegalName: name + " Pharma Pvt Ltd", DisplayName: name,
		AdminEmail: addr, AdminPassword: password, AdminFirstName: "Asha", AdminLastName: "Verma",
	})
	if err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
	return company{tenant: string(out.TenantID), membership: string(out.MembershipID), email: addr.String(), password: password}
}

// makeSuperAdmin gives the member the platform role cmd/bootstrap seeds.
func (s stack) makeSuperAdmin(t *testing.T, c company) {
	t.Helper()
	tenantID := tenancy.ID(c.tenant)
	ctx := tenancy.WithID(t.Context(), tenantID)
	tx := pg.NewTransactor(s.pool)
	super, err := role.New(role.ID(uuid.NewString()), tenantID, role.SystemRoles.Platform.SuperAdmin, true, 1, true, time.Now())
	if err != nil {
		t.Fatalf("super admin role: %v", err)
	}
	if err := adapters.NewRoleRepository(s.pool, tx).Add(ctx, super); err != nil {
		t.Fatalf("add role: %v", err)
	}
	err = adapters.NewMembershipRepository(s.pool, tx).UpdateByID(ctx, tenantID, memberid.ID(c.membership),
		func(m *membership.Membership) (bool, error) { return true, m.AssignRole(super.ID(), time.Now()) })
	if err != nil {
		t.Fatalf("assign role: %v", err)
	}
}

func (s stack) login(t *testing.T, addr, password string) ports.LoginResponse {
	t.Helper()
	var out ports.LoginResponse
	s.call(t, "", http.MethodPost, "/api/v1/auth/login", ports.LoginRequest{Email: addr, Password: password}, http.StatusOK, &out)
	return out
}

// signIn is a sign-in past the temporary credential.
func (s stack) signIn(t *testing.T, addr, password string) ports.LoginResponse {
	t.Helper()
	identitytest.ClearMustChangePassword(t, s.pool, addr)
	return s.login(t, addr, password)
}

// send is one request; headers are name, value pairs.
func (s stack) send(t *testing.T, token, method, path string, body any, headers ...string) (int, []byte, http.Header) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.url+path, r)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return resp.StatusCode, b, resp.Header
}

func (s stack) status(t *testing.T, token, method, path string, body any) int {
	t.Helper()
	code, _, _ := s.send(t, token, method, path, body)
	return code
}

// call wants the status and decodes the answer into out (a problem body too).
func (s stack) call(t *testing.T, token, method, path string, body any, want int, out any, headers ...string) http.Header {
	t.Helper()
	code, b, h := s.send(t, token, method, path, body, headers...)
	if code != want {
		t.Fatalf("%s %s = %d %s, want %d", method, path, code, b, want)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("decode %s: %v", b, err)
		}
	}
	return h
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !done() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

func totpCode(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatalf("totp: %v", err)
	}
	return code
}

func wantNoStore(t *testing.T, what string, h http.Header) {
	t.Helper()
	if got := h.Get("Cache-Control"); !slices.Contains([]string{"no-store", "no-store, private"}, got) {
		t.Errorf("%s: Cache-Control = %q, want no-store", what, got)
	}
}
