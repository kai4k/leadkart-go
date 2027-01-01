package ports_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/alicebob/miniredis/v2"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest/permissionrequesttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy/rolehierarchytest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/redis/go-redis/v9"
	"go/ast"
	"go/parser"
	"go/token"
	"gopkg.in/yaml.v3"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Round 2 item 11: the MFA bodies carrying a secret, a recovery code or a code never print it, and
// their JSON is still the answer (no MarshalText: the owner reads the codes once).
func TestMfaBodies_RedactInEveryPrinterButNotOnTheWire(t *testing.T) {
	t.Parallel()
	const (
		secret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
		uri    = "otpauth://totp/LeadKart:a@b.test?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
		code   = "k7m2-p9q4-x3"
		token  = "challenge-token-abc123"
	)
	leaks := []string{secret, uri, code, token, "k7m2"}
	for _, c := range []struct {
		name string
		v    any
		wire string
	}{
		{"ports.MfaSecretResponse", ports.MfaSecretResponse{Secret: secret, OTPAuthURI: uri}, secret},
		{"ports.MfaCodeRequest", ports.MfaCodeRequest{MfaToken: token, Code: code}, code},
		{"ports.MfaCodeOnlyRequest", ports.MfaCodeOnlyRequest{Code: code}, code},
		{"ports.MfaEnrolmentConfirmationResponse", ports.MfaEnrolmentConfirmationResponse{RecoveryCodes: []string{code}}, code},
		{"ports.RecoveryCodesResponse", ports.RecoveryCodesResponse{RecoveryCodes: []string{code}}, code},
		// round 3, M-B: the challenge and company-choice tokens
		{"ports.MfaChallengeProblem", ports.MfaChallengeProblem{MfaToken: token}, token},
		{"ports.MfaTokenRequest", ports.MfaTokenRequest{MfaToken: token}, token},
		{"ports.CompanyChoiceDto", ports.CompanyChoiceDto{CompanyChoiceToken: token}, token},
		{"ports.CompanyChoiceRequiredProblem", ports.CompanyChoiceRequiredProblem{CompanyChoiceToken: token}, token},
		{"ports.CompanyChoiceListRequest", ports.CompanyChoiceListRequest{CompanyChoiceToken: token}, token},
		{"ports.CompanyChoiceRequest", ports.CompanyChoiceRequest{CompanyChoiceToken: token}, token},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, p := range identitytest.WireRedactionProblems(c.v, c.name, leaks...) {
				t.Error(p)
			}
			body, err := json.Marshal(c.v)
			if err != nil || !strings.Contains(string(body), c.wire) {
				t.Fatalf("the JSON body lost what it answers: %s, %v", body, err)
			}
		})
	}
}

// Ids supplied in a request BODY must reach the command in canonical form,
// whatever spelling the client used (uuid.Parse accepts all of these).

const (
	bodyManager = "0190a000-0000-7000-8000-0000000000dd"
	bodyRoleB   = "0190a000-0000-7000-8000-0000000000ab"
)

var bodyNow = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

func idSpellings(canonical string) map[string]string {
	return map[string]string{
		"canonical":  canonical,
		"uppercase":  strings.ToUpper(canonical),
		"urn":        "urn:uuid:" + canonical,
		"braces":     "{" + canonical + "}",
		"hyphenless": strings.ReplaceAll(canonical, "-", ""),
	}
}

type inlineUoW struct{}

func (inlineUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

type bodyLock struct{}

func (bodyLock) LockTenantAuthority(context.Context, tenancy.ID) error { return nil }

// everyAttempt is the attempt budget of a test that is not about budgets: every attempt allowed.
type everyAttempt struct{}

func (everyAttempt) Allow(string) (bool, time.Duration) { return true, 0 }

// bodyPersons answers GetByID with an active person for any id.
type bodyPersons struct{ person.Repository }

func (bodyPersons) GetByID(_ context.Context, id person.ID) (*person.Person, error) {
	addr, err := email.New(strings.ReplaceAll(string(id), "-", "") + "@body.test")
	if err != nil {
		return nil, err
	}
	return person.New(id, addr, "A", "B", bodyNow)
}

// bodyAdminClaims are claims of an Administrator-rank caller (the actor the
// port builds from them is rank 10).
func bodyAdminClaims(perms ...string) *jwt.Claims {
	c := azClaims(perms...)
	rank := authority.RankAdmin.Int()
	c.Rank = &rank
	return c
}

// bodyImpersonating is bodyAdminClaims as an impersonation session: a LeadKart platform operator acting
// inside the company, the only tenant-side caller that may create, edit or delete roles (owner ruling
// 2026-11-25, ADR 0073 addendum).
func bodyImpersonating(perms ...string) *jwt.Claims {
	c := bodyAdminClaims(perms...)
	c.Act = &jwt.ActClaim{Sub: c.Subject, SessionID: "session", Reason: "support"}
	return c
}

// impersonatingFor returns c as an impersonation session when perm is a platform-managed role
// permission, and c unchanged otherwise.
func impersonatingFor(perm string, c *jwt.Claims) *jwt.Claims {
	if permission.IsPlatformManagedRole(perm) {
		c.Act = &jwt.ActClaim{Sub: c.Subject, SessionID: "session", Reason: "support"}
	}
	return c
}

// bodyRoles is a role repository holding one live custom role per id at the
// given hierarchy level (tenant azTenant).
func bodyRoles(t *testing.T, levels map[string]int) *roletest.FakeRepository {
	t.Helper()
	repo := roletest.NewFakeRepository()
	n := 0
	for id, level := range levels {
		n++
		r, err := role.New(role.ID(id), tenancy.ID(azTenant), "Custom Role "+strconv.Itoa(n), false, level, false, bodyNow)
		if err != nil {
			t.Fatalf("role.New: %v", err)
		}
		if err := repo.Add(t.Context(), r); err != nil {
			t.Fatalf("roles.Add: %v", err)
		}
	}
	return repo
}

const bodyMgrRole = "0190a000-0000-7000-8000-0000000000b1"

// bodyManagerWorld holds a manager-level member (bodyManager) so the
// manager-link command has an eligible, more senior manager to load.
func bodyManagerWorld(t *testing.T, repo *membershiptest.FakeRepository) *roletest.FakeRepository {
	t.Helper()
	roles := roletest.NewFakeRepository()
	r, err := role.New(role.ID(bodyMgrRole), tenancy.ID(azTenant), "Mgr", false, 20, false, bodyNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := roles.Add(t.Context(), r); err != nil {
		t.Fatalf("roles.Add: %v", err)
	}
	m, err := membership.New(memberid.ID(bodyManager), "0190a000-0000-7000-8000-0000000000e2", tenancy.ID(azTenant), "", bodyNow)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	if err := m.AssignRole(role.ID(bodyMgrRole), bodyNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	if err := repo.Add(t.Context(), m); err != nil {
		t.Fatalf("repo.Add: %v", err)
	}
	return roles
}

func newBodyMembership(t *testing.T, repo *membershiptest.FakeRepository, id string) {
	t.Helper()
	m, err := membership.New(memberid.ID(id), "0190a000-0000-7000-8000-0000000000e1", tenancy.ID(azTenant), "", bodyNow)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	if err := repo.Add(t.Context(), m); err != nil {
		t.Fatalf("repo.Add: %v", err)
	}
}

func TestBodyID_ManagerIDReachesCommandCanonical(t *testing.T) {
	t.Parallel()
	for name, spelled := range idSpellings(bodyManager) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := membershiptest.NewFakeRepository()
			newBodyMembership(t, repo, azOther)
			roles := bodyManagerWorld(t, repo)
			seedBodyActor(t, repo, roles)
			var a app.Application
			a.Commands.AssignUserManager = command.NewAssignUserManagerHandler(inlineUoW{}, bodyLock{}, repo, roles, bodyPersons{}, membershiptest.NewFakeReportingHistory(), func() time.Time { return bodyNow })
			a.Queries.GetUser = query.NewGetUserHandler(repo, bodyPersons{})
			rec := azServeApp(t, a, bodyAdminClaims(permission.IdentityPermissions.Users.Update, permission.IdentityPermissions.Users.View), "PUT",
				"/api/v1/users/"+azOther+"/manager", `{"manager_id":"`+spelled+`"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			m, err := repo.GetByID(t.Context(), tenancy.ID(azTenant), memberid.ID(azOther))
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if got := string(m.ReportsTo()); got != bodyManager {
				t.Errorf("ReportsTo = %q, want canonical %q", got, bodyManager)
			}
		})
	}
}

func TestBodyID_ManagerIDSelfSpellingRejected(t *testing.T) {
	t.Parallel()
	for name, spelled := range idSpellings(azOther) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := membershiptest.NewFakeRepository()
			newBodyMembership(t, repo, azOther)
			var a app.Application
			a.Commands.AssignUserManager = command.NewAssignUserManagerHandler(inlineUoW{}, bodyLock{}, repo, roletest.NewFakeRepository(), bodyPersons{}, membershiptest.NewFakeReportingHistory(), func() time.Time { return bodyNow })
			rec := azServeApp(t, a, bodyAdminClaims(permission.IdentityPermissions.Users.Update, permission.IdentityPermissions.Users.View), "PUT",
				"/api/v1/users/"+azOther+"/manager", `{"manager_id":"`+spelled+`"}`)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status %d %s, want 422", rec.Code, rec.Body.String())
			}
			m, _ := repo.GetByID(t.Context(), tenancy.ID(azTenant), memberid.ID(azOther))
			if !m.ReportsTo().IsZero() {
				t.Errorf("ReportsTo = %q, want unset", m.ReportsTo())
			}
		})
	}
}

func TestBodyID_UnparseableBodyIDsAre400(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, tc := range []struct {
		name, method, path, body, code string
		perm                           string
	}{
		{"manager", "PUT", "/api/v1/users/" + azOther + "/manager", `{"manager_id":"nope"}`, "invalid_manager_id", p.Users.Update},
		{"role", "POST", "/api/v1/users/" + azOther + "/roles", `{"role_id":"nope"}`, "invalid_role_id", p.Roles.Assign},
		{"parent", "PATCH", "/api/v1/roles/" + azRole + "/parent", `{"parent_role_id":"nope","reason":"valid reason text"}`, "invalid_role_id", p.Roles.Update},
	} {
		rec := azServe(t, impersonatingFor(tc.perm, azClaims(tc.perm)), tc.method, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%s: %d %s, want 400 %s", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
	}
}

func TestBodyID_RoleIDReachesCommandCanonicalAndDedups(t *testing.T) {
	t.Parallel()
	for name, spelled := range idSpellings(bodyRoleB) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mems := membershiptest.NewFakeRepository()
			newBodyMembership(t, mems, azOther)
			roles := roletest.NewFakeRepository()
			r, err := role.New(role.ID(bodyRoleB), tenancy.ID(azTenant), "Rep", false, 50, false, bodyNow)
			if err != nil {
				t.Fatalf("role.New: %v", err)
			}
			if err := roles.Add(t.Context(), r); err != nil {
				t.Fatalf("roles.Add: %v", err)
			}
			seedBodyActor(t, mems, roles)
			var a app.Application
			a.Commands.AssignUserRole = command.NewAssignUserRoleHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, command.NewEmailChangeRerouter(emailchangetest.NewFakeRepository()), func() time.Time { return bodyNow })
			a.Queries.GetUser = query.NewGetUserHandler(mems, bodyPersons{})
			// users.view too: the 200 is the GET's body, which only a viewer receives (ADR 0074)
			claims := bodyAdminClaims(permission.IdentityPermissions.Roles.Assign, permission.IdentityPermissions.Users.View)
			path := "/api/v1/users/" + azOther + "/roles"
			// Canonical assignment first, then the spelled one: the second must
			// dedup (one assignment, canonical) exactly like a canonical repeat.
			for _, body := range []string{`{"role_id":"` + bodyRoleB + `"}`, `{"role_id":"` + spelled + `"}`} {
				if rec := azServeApp(t, a, claims, "POST", path, body); rec.Code != http.StatusOK {
					t.Fatalf("assign %s: %d %s", body, rec.Code, rec.Body.String())
				}
			}
			m, _ := mems.GetByID(t.Context(), tenancy.ID(azTenant), memberid.ID(azOther))
			got := m.RoleAssignments()
			if len(got) != 1 || string(got[0]) != bodyRoleB {
				t.Errorf("RoleAssignments = %v, want exactly [%s]", got, bodyRoleB)
			}
		})
	}
}

func TestBodyID_ParentRoleIDReachesCommandCanonical(t *testing.T) {
	t.Parallel()
	for name, spelled := range idSpellings(bodyRoleB) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			edges := rolehierarchytest.NewFakeRepository()
			roles := bodyRoles(t, map[string]int{azRole: 60, bodyRoleB: 40})
			mems := membershiptest.NewFakeRepository()
			seedBodyActor(t, mems, roles)
			var a app.Application
			a.Commands.SetRoleParent = command.NewSetRoleParentHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, edges,
				func() time.Time { return bodyNow }, func() rolehierarchy.ID { return "0190a000-0000-7000-8000-0000000000f1" })
			a.Queries.GetRole = query.NewGetRoleHandler(roles, edges)
			rec := azServeApp(t, a, bodyImpersonating(permission.IdentityPermissions.Roles.Update, permission.IdentityPermissions.Roles.View), "PATCH",
				"/api/v1/roles/"+azRole+"/parent", `{"parent_role_id":"`+spelled+`","reason":"reorganise the tree"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			e, err := edges.GetActiveByChild(t.Context(), tenancy.ID(azTenant), role.ID(azRole))
			if err != nil {
				t.Fatalf("GetActiveByChild: %v", err)
			}
			if got := string(e.ParentRoleID()); got != bodyRoleB {
				t.Errorf("ParentRoleID = %q, want canonical %q", got, bodyRoleB)
			}
		})
	}
}

func TestBodyID_CreateRoleParentReachesCommandCanonical(t *testing.T) {
	t.Parallel()
	const newRole = "0190a000-0000-7000-8000-0000000000f2"
	for name, spelled := range idSpellings(bodyRoleB) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			roles, edges := bodyRoles(t, map[string]int{bodyRoleB: 40}), rolehierarchytest.NewFakeRepository()
			mems := membershiptest.NewFakeRepository()
			seedBodyActor(t, mems, roles)
			var a app.Application
			a.Commands.CreateRole = command.NewCreateRoleHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, edges,
				func() time.Time { return bodyNow }, func() role.ID { return newRole }, func() rolehierarchy.ID { return "0190a000-0000-7000-8000-0000000000f1" })
			a.Queries.GetRole = query.NewGetRoleHandler(roles, edges)
			rec := azServeApp(t, a, bodyImpersonating(permission.IdentityPermissions.Roles.Create), "POST", "/api/v1/roles",
				`{"name":"Field Rep","hierarchy_level":50,"parent_role_id":"`+spelled+`"}`)
			if rec.Code != http.StatusCreated {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			e, err := edges.GetActiveByChild(t.Context(), tenancy.ID(azTenant), role.ID(newRole))
			if err != nil {
				t.Fatalf("GetActiveByChild: %v", err)
			}
			if got := string(e.ParentRoleID()); got != bodyRoleB {
				t.Errorf("ParentRoleID = %q, want canonical %q", got, bodyRoleB)
			}
		})
	}
}

func TestBodyID_PaddedAndNilBodyIDsAreRejected(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	op := azClaims(p.Platform.ImpersonationManage)
	op.TenantSlug, op.IsPlatform = authn.PlatformTenantSlug, true
	for name, bad := range map[string]string{
		"leading space":  " " + bodyRoleB,
		"trailing space": bodyRoleB + " ",
		"wrapped":        " " + bodyRoleB + " ",
		"nil uuid":       "00000000-0000-0000-0000-000000000000",
	} {
		rec := azServe(t, bodyImpersonating(p.Roles.Create), "POST", "/api/v1/roles", `{"name":"x","hierarchy_level":50,"parent_role_id":"`+bad+`"}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_role_id") {
			t.Errorf("create role, parent %s: %d %s, want 400 invalid_role_id", name, rec.Code, rec.Body.String())
		}
		rec = azServe(t, op, "POST", "/api/v1/platform/impersonation/sessions", `{"target_tenant_id":"`+bad+`","reason":"support ticket 123"}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_tenant_id") {
			t.Errorf("impersonation, target %s: %d %s, want 400 invalid_tenant_id", name, rec.Code, rec.Body.String())
		}
	}
}

const bodyActorRole = "0190a000-0000-7000-8000-0000000000a9"

// seedBodyActor stores the caller's own membership (azSelf) holding an
// Administrator-level role with tenant.admin, the facts the commands re-read
// for the acting member inside the locked transaction; bodyAdminClaims is what
// a token for that member carries.
func seedBodyActor(t *testing.T, mems *membershiptest.FakeRepository, roles *roletest.FakeRepository) {
	t.Helper()
	r, err := role.New(role.ID(bodyActorRole), tenancy.ID(azTenant), "Body Admin", false, role.HierarchyLevelAdmin, false, bodyNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := r.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Meta.TenantAdmin), bodyNow); err != nil {
		t.Fatalf("GrantPermission: %v", err)
	}
	if err := roles.Add(t.Context(), r); err != nil {
		t.Fatalf("roles.Add: %v", err)
	}
	m, err := membership.New(memberid.ID(azSelf), person.ID(azSelf), tenancy.ID(azTenant), "", bodyNow)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	if err := m.AssignRole(r.ID(), bodyNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	if err := mems.Add(t.Context(), m); err != nil {
		t.Fatalf("mems.Add: %v", err)
	}
}

// UpdateByID runs fn on a synthesised person; nothing is persisted (the stamp
// rotation that follows an authority change needs a writable person).
func (p bodyPersons) GetByIDExclusive(ctx context.Context, id person.ID) (*person.Person, error) {
	return p.GetByID(ctx, id)
}

func (p bodyPersons) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	got, err := p.GetByID(ctx, id)
	if err != nil {
		return err
	}
	_, err = fn(got)
	return err
}

// An operator who has lost platform.impersonation.manage can still close the
// session they opened; nobody can close someone else's, and a principal that is
// not a platform operator cannot reach the route at all.
func TestEndImpersonationSession_OwnSessionNeedsNoPermission(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	operator := func(subject string, perms ...string) *jwt.Claims {
		c := azClaims(perms...)
		c.TenantSlug, c.IsPlatform, c.Subject = authn.PlatformTenantSlug, true, subject
		return c
	}
	const owner, other = "0190a000-0000-7000-8000-0000000000a1", "0190a000-0000-7000-8000-0000000000a2"
	setup := func(t *testing.T) (app.Application, *identitytest.ImpersonationMemoryStore, string) {
		t.Helper()
		store := identitytest.NewImpersonationMemoryStore(func() time.Time { return now })
		sess, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), owner, "22222222-2222-4222-8222-222222222222", "investigate-customer-issue-ticket-1234", 30*time.Minute, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Add(t.Context(), sess); err != nil {
			t.Fatal(err)
		}
		var a app.Application
		a.Commands.EndImpersonationSession = command.NewEndImpersonationSessionHandler(store, inlineUoW{}, droppedEvents{}, func() time.Time { return now })
		return a, store, string(sess.ID())
	}
	exists := func(t *testing.T, store *identitytest.ImpersonationMemoryStore, id string) bool {
		t.Helper()
		_, err := store.GetByID(t.Context(), impersonation.ID(id))
		return err == nil
	}

	t.Run("owner without the permission ends it", func(t *testing.T) {
		t.Parallel()
		a, store, id := setup(t)
		if rec := azServeApp(t, a, operator(owner), "DELETE", "/api/v1/platform/impersonation/sessions/"+id, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("status %d %s, want 204", rec.Code, rec.Body.String())
		}
		if exists(t, store, id) {
			t.Error("session survived its owner ending it")
		}
	})
	t.Run("owner with the permission ends it", func(t *testing.T) {
		t.Parallel()
		a, store, id := setup(t)
		if rec := azServeApp(t, a, operator(owner, permission.IdentityPermissions.Platform.ImpersonationManage), "DELETE", "/api/v1/platform/impersonation/sessions/"+id, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("status %d, want 204", rec.Code)
		}
		if exists(t, store, id) {
			t.Error("session survived")
		}
	})
	t.Run("another operator cannot end it", func(t *testing.T) {
		t.Parallel()
		a, store, id := setup(t)
		for name, c := range map[string]*jwt.Claims{
			"no permission":   operator(other),
			"with permission": operator(other, permission.IdentityPermissions.Platform.ImpersonationManage),
		} {
			if rec := azServeApp(t, a, c, "DELETE", "/api/v1/platform/impersonation/sessions/"+id, ""); rec.Code != http.StatusNoContent {
				t.Errorf("%s: status %d, want the idempotent 204", name, rec.Code)
			}
			if !exists(t, store, id) {
				t.Fatalf("%s: another operator ended the session", name)
			}
		}
	})
	t.Run("a tenant principal cannot reach the route", func(t *testing.T) {
		t.Parallel()
		a, store, id := setup(t)
		tenantPrincipal := azClaims(permission.IdentityPermissions.Meta.TenantAdmin, permission.IdentityPermissions.Platform.ImpersonationManage)
		tenantPrincipal.Subject = owner
		if rec := azServeApp(t, a, tenantPrincipal, "DELETE", "/api/v1/platform/impersonation/sessions/"+id, ""); rec.Code != http.StatusForbidden {
			t.Errorf("status %d, want 403", rec.Code)
		}
		if !exists(t, store, id) {
			t.Error("a tenant principal ended a platform session")
		}
	})
}

// droppedEvents takes the session events and keeps none: these tests look at the session store.
type droppedEvents struct{}

func (droppedEvents) EnqueueInTx(context.Context, ...integrationevents.Event) error { return nil }

// spyBudget is a company bulk budget that records the keys it was asked to spend and answers ok.
type spyBudget struct {
	ok   bool
	keys []string
}

func (b *spyBudget) Allow(key string) (bool, time.Duration) {
	b.keys = append(b.keys, key)
	return b.ok, 2 * time.Second
}

// The team import spends the company's bulk budget at its port, after the chunk's start is checked
// (review l0 concern 3): a commit without X-Command-Id is 400 and spends nothing; a spent budget is
// 429 with Retry-After, and the command never runs.
func TestImportUsers_SpendsTheCompanyBudgetAfterTheStartCheck(t *testing.T) {
	t.Parallel()
	serve := func(budget *spyBudget, dryRun bool) *httptest.ResponseRecorder {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		mux := http.NewServeMux()
		c := azClaims(permission.IdentityPermissions.Users.Import)
		ports.AddBulkRoutes(mux, logger, app.Application{}, budget, tokenVerifier{"tok": c}, stubStampValidator{})
		body, _ := json.Marshal(map[string]any{"dry_run": dryRun, "import_id": "0190a000-0000-7000-8000-0000000000e1", "file_name": "team.xlsx", "rows": []map[string]string{{"email": faketest.New(t).Email("a")}}})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/users/bulk", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	budget := &spyBudget{ok: true}
	rec := serve(budget, false)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), bulkimport.ErrCodeCommandIDRequired) {
		t.Fatalf("commit without a command id: %d %s, want 400 %s", rec.Code, rec.Body.String(), bulkimport.ErrCodeCommandIDRequired)
	}
	if len(budget.keys) != 0 {
		t.Fatalf("a refused commit spent %v", budget.keys)
	}

	budget = &spyBudget{ok: false}
	rec = serve(budget, true)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("spent budget: %d Retry-After %q, want 429 2", rec.Code, rec.Header().Get("Retry-After"))
	}
	if want := []string{"bulk-import:" + azTenant}; len(budget.keys) != 1 || budget.keys[0] != want[0] {
		t.Fatalf("budget keys = %v, want %v", budget.keys, want)
	}
}

// A caller whose claims build no valid actor (here: a malformed membership id)
// reaches the approver queue as the zero actor; the command refuses it and the
// route answers 403 forbidden, not a 500.
func TestApproverQueue_ZeroActorAnswers403(t *testing.T) {
	t.Parallel()
	var a app.Application
	a.Commands.ListDecidablePermissionRequests = command.NewListDecidablePermissionRequestsHandler(inlineUoW{},
		permissionrequesttest.NewFakeRepository(), membershiptest.NewFakeRepository(), roletest.NewFakeRepository(), bodyPersons{}, func() time.Time { return bodyNow })
	c := azClaims()
	c.MembershipID = "not-a-uuid"
	rec := azServeApp(t, a, c, "GET", "/api/v1/permission-requests?role=approver", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d %s, want 403", rec.Code, rec.Body.String())
	}
}

// "Sign out my other devices" keeps the session the access token names, counts
// only the sessions it ended, and never quietly becomes "sign out everything".
func TestRevokeAllSessions_ExceptCurrentKeepsTheTokensOwnSession(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	claims := azClaims()
	const mine, other1, other2 = "0190a000-0000-7000-8000-00000000f001", "0190a000-0000-7000-8000-00000000f002", "0190a000-0000-7000-8000-00000000f003"
	setup := func(t *testing.T) (app.Application, *refreshtokentest.FakeRepository) {
		t.Helper()
		repo := refreshtokentest.NewFakeRepository()
		for _, id := range []string{mine, other1, other2} {
			pair, err := refreshmint.Mint()
			if err != nil {
				t.Fatal(err)
			}
			f, err := refreshtoken.NewFamily(refreshtoken.FamilyID(id), refreshtoken.TokenID(ids.NewV7().String()), person.ID(claims.Subject), tenancy.ID(azTenant), "device", pair.Hash, time.Hour, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.Add(t.Context(), f); err != nil {
				t.Fatal(err)
			}
		}
		var a app.Application
		a.Commands.RevokeAllSessions = command.NewRevokeAllSessionsHandler(repo, persontest.NewFakeRepository(), inlineUoW{}, func() time.Time { return now })
		return a, repo
	}
	active := func(t *testing.T, repo *refreshtokentest.FakeRepository) map[string]bool {
		t.Helper()
		fams, err := repo.ListActiveForPerson(t.Context(), person.ID(claims.Subject))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, f := range fams {
			out[f.ID().String()] = true
		}
		return out
	}
	count := func(t *testing.T, body []byte) int {
		t.Helper()
		var r struct {
			RevokedCount int `json:"revoked_count"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		return r.RevokedCount
	}

	for name, body := range map[string]string{
		"a misspelt flag":          `{"exceptCurrent":true}`,
		"a flag next to a typo":    `{"except_current":true,"reasn":"x"}`,
		"a second JSON value":      `{"except_current":true}{"except_current":false}`,
		"a string where a bool is": `{"except_current":"true"}`,
	} {
		t.Run("refused and revokes nothing: "+name, func(t *testing.T) {
			t.Parallel()
			a, repo := setup(t)
			c := *claims
			c.FamilyID = mine
			rec := azServeApp(t, a, &c, http.MethodDelete, "/api/v1/auth/sessions", body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d body %s, want 400", rec.Code, rec.Body.String())
			}
			if len(active(t, repo)) != 3 {
				t.Errorf("a refused body revoked sessions: %v", active(t, repo))
			}
		})
	}
	t.Run("an empty body is still the documented revoke-everything", func(t *testing.T) {
		t.Parallel()
		a, repo := setup(t)
		c := *claims
		c.FamilyID = mine
		if rec := azServeApp(t, a, &c, http.MethodDelete, "/api/v1/auth/sessions", ""); rec.Code != http.StatusOK || len(active(t, repo)) != 0 {
			t.Fatalf("empty body: status %d, active %v, want 200 and none left", rec.Code, active(t, repo))
		}
	})

	t.Run("except_current keeps the token's own session and counts the others", func(t *testing.T) {
		t.Parallel()
		a, repo := setup(t)
		c := *claims
		c.FamilyID = mine
		rec := azServeApp(t, a, &c, http.MethodDelete, "/api/v1/auth/sessions", `{"except_current":true}`)
		if rec.Code != http.StatusOK || count(t, rec.Body.Bytes()) != 2 {
			t.Fatalf("status %d body %s, want 200 with revoked_count 2 (the kept session is not counted)", rec.Code, rec.Body.String())
		}
		if got := active(t, repo); len(got) != 1 || !got[mine] {
			t.Errorf("active sessions after = %v, want only the current one", got)
		}
	})
	t.Run("without the flag everything goes, as before", func(t *testing.T) {
		t.Parallel()
		c := *claims
		c.FamilyID = mine
		for _, body := range []string{``, `{}`, `{"except_current":false}`} {
			a, repo := setup(t)
			rec := azServeApp(t, a, &c, http.MethodDelete, "/api/v1/auth/sessions", body)
			if rec.Code != http.StatusOK || count(t, rec.Body.Bytes()) != 3 || len(active(t, repo)) != 0 {
				t.Errorf("body %q: status %d %s, active %v; want all 3 revoked", body, rec.Code, rec.Body.String(), active(t, repo))
			}
		}
	})
	t.Run("a token that cannot name its session is refused, nothing is revoked", func(t *testing.T) {
		t.Parallel()
		a, repo := setup(t)
		c := *claims
		c.FamilyID = ""
		// One device at a time: authn refuses a token that names no session before any
		// route runs (the route's own 409 current_session_unknown stays as the second
		// layer).
		rec := azServeApp(t, a, &c, http.MethodDelete, "/api/v1/auth/sessions", `{"except_current":true}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d %s, want 401 unauthenticated", rec.Code, rec.Body.String())
		}
		if got := active(t, repo); len(got) != 3 {
			t.Errorf("a refused call revoked sessions: %v", got)
		}
	})
	t.Run("a body that does not parse is refused, never read as 'everything'", func(t *testing.T) {
		t.Parallel()
		a, repo := setup(t)
		c := *claims
		c.FamilyID = mine
		for _, body := range []string{`{"except_current":"true"}`, `{"except_current":`, `[]`, `7`} {
			rec := azServeApp(t, a, &c, http.MethodDelete, "/api/v1/auth/sessions", body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("body %q: status %d %s, want 400", body, rec.Code, rec.Body.String())
			}
		}
		if got := active(t, repo); len(got) != 3 {
			t.Errorf("a refused call revoked sessions: %v", got)
		}
	})
}

// holderCounts is a fixed answer for the active holders of each role.
type holderCounts map[role.ID]int

func (h holderCounts) CountActiveHolders(context.Context, tenancy.ID) (map[role.ID]int, error) {
	return h, nil
}

func (h holderCounts) CountActiveHoldersOf(_ context.Context, _ tenancy.ID, id role.ID) (int, error) {
	return h[id], nil
}

// singleRoleOnly answers the one-role count and refuses the company-wide grouped one.
type singleRoleOnly struct{ holderCounts }

func (singleRoleOnly) CountActiveHolders(context.Context, tenancy.ID) (map[role.ID]int, error) {
	return nil, errors.New("the grouped count of every role was asked for one role")
}

// RG2-M12: GET /roles/{id} counts the holders of that one role, never every role of the company.
func TestRoles_DetailCountsOnlyItsOwnHolders(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	roles := bodyRoles(t, map[string]int{azRole: 60})
	edges := rolehierarchytest.NewFakeRepository()
	var a app.Application
	a.Queries.GetRole = query.NewGetRoleHandler(roles, edges)
	a.Queries.CountRoleHolders = query.NewCountRoleHoldersHandler(singleRoleOnly{holderCounts{role.ID(azRole): 4}})
	rec := azServeApp(t, a, azClaims(p.Roles.View, p.Users.View), http.MethodGet, "/api/v1/roles/"+azRole, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	var one struct {
		MemberCount *int `json:"member_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil || one.MemberCount == nil || *one.MemberCount != 4 {
		t.Fatalf("member_count = %v, %v; want 4", one.MemberCount, err)
	}
}

// C4-1: each role carries how many active members hold it, to a caller who may read the roster.
func TestRoles_MemberCountFollowsTheRosterGate(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	build := func(t *testing.T) app.Application {
		t.Helper()
		roles := bodyRoles(t, map[string]int{azRole: 60})
		edges := rolehierarchytest.NewFakeRepository()
		var a app.Application
		a.Queries.GetRole = query.NewGetRoleHandler(roles, edges)
		a.Queries.ListRoles = query.NewListRolesHandler(roles, edges)
		a.Queries.CountRoleHolders = query.NewCountRoleHoldersHandler(holderCounts{role.ID(azRole): 3})
		return a
	}
	memberCount := func(t *testing.T, body []byte, list bool) (int, bool) {
		t.Helper()
		var one struct {
			MemberCount *int `json:"member_count"`
		}
		if list {
			var l struct {
				Roles []struct {
					MemberCount *int `json:"member_count"`
				} `json:"roles"`
			}
			if err := json.Unmarshal(body, &l); err != nil || len(l.Roles) != 1 {
				t.Fatalf("list body: %v %s", err, body)
			}
			one = l.Roles[0]
		} else if err := json.Unmarshal(body, &one); err != nil {
			t.Fatalf("role body: %v %s", err, body)
		}
		if one.MemberCount == nil {
			return 0, false
		}
		return *one.MemberCount, true
	}

	for _, route := range []struct {
		name, path string
		list       bool
	}{{"list", "/api/v1/roles", true}, {"detail", "/api/v1/roles/" + azRole, false}} {
		t.Run(route.name+" with users.view", func(t *testing.T) {
			t.Parallel()
			rec := azServeApp(t, build(t), azClaims(p.Roles.View, p.Users.View), http.MethodGet, route.path, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			if n, ok := memberCount(t, rec.Body.Bytes(), route.list); !ok || n != 3 {
				t.Errorf("member_count = %d (present %v), want 3", n, ok)
			}
		})
		t.Run(route.name+" without users.view", func(t *testing.T) {
			t.Parallel()
			rec := azServeApp(t, build(t), azClaims(p.Roles.View), http.MethodGet, route.path, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			if _, ok := memberCount(t, rec.Body.Bytes(), route.list); ok {
				t.Errorf("member_count present for a caller without identity.users.view: %s", rec.Body.String())
			}
		})
	}
}

// A role nobody holds still says 0 to a caller who may read the count.
func TestRoles_MemberCountIsZeroForAnUnheldRole(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	roles := bodyRoles(t, map[string]int{azRole: 60})
	var a app.Application
	a.Queries.GetRole = query.NewGetRoleHandler(roles, rolehierarchytest.NewFakeRepository())
	a.Queries.CountRoleHolders = query.NewCountRoleHoldersHandler(holderCounts{})
	rec := azServeApp(t, a, azClaims(p.Roles.View, p.Users.View), http.MethodGet, "/api/v1/roles/"+azRole, "")
	var got struct {
		MemberCount *int `json:"member_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.MemberCount == nil || *got.MemberCount != 0 {
		t.Errorf("body %s (%v), want member_count 0", rec.Body.String(), err)
	}
}

type tokenVerifier map[string]*jwt.Claims

func (v tokenVerifier) Verify(tok string) (*jwt.Claims, error) {
	if c, ok := v[tok]; ok {
		return c, nil
	}
	return nil, errors.New("unknown token")
}

const (
	azTenant = "0190a000-0000-7000-8000-000000000001"
	azSelf   = "0190a000-0000-7000-8000-0000000000aa"
	azOther  = "0190a000-0000-7000-8000-0000000000bb"
	azRole   = "0190a000-0000-7000-8000-0000000000cc"
)

func azClaims(perms ...string) *jwt.Claims {
	// Rank 10 (Administrator tier): identity.users.create is satisfied only at that tier
	// or above (owner ruling 2026-11-21); the route table below is about permissions.
	adminRank := 10
	c := &jwt.Claims{TenantID: azTenant, TenantSlug: "acme", MembershipID: azSelf, SecurityStamp: "stamp", FamilyID: "0190a000-0000-7000-8000-0000000000f1", Rank: &adminRank, Permissions: perms}
	c.Subject = "0190a000-0000-7000-8000-0000000000ff"
	return c
}

func azServe(t *testing.T, c *jwt.Claims, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return azServeApp(t, app.Application{}, c, method, path, body)
}

func azServeApp(t *testing.T, a app.Application, c *jwt.Claims, method, path, body string, headers ...[2]string) *httptest.ResponseRecorder {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	ports.AddRoutes(mux, logger, a, tokenVerifier{"tok": c}, stubStampValidator{})
	ports.AddBulkRoutes(mux, logger, a, everyAttempt{}, tokenVerifier{"tok": c}, stubStampValidator{})
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	for _, h := range headers {
		req.Header.Set(h[0], h[1])
	}
	rec := httptest.NewRecorder()
	// An impersonation token writes only into an active company: answer "active" for every tenant.
	active := func(context.Context, string) (authn.TenantScopeState, error) { return authn.TenantScopeActive, nil }
	httpmw.Recover(logger)(authn.TenantScope(active, logger)(mux)).ServeHTTP(rec, req)
	return rec
}

func gatePassed(code int) bool {
	return code != http.StatusUnauthorized && code != http.StatusForbidden
}

func TestRouteAuthz_IdentityRoutesRequirePermissions(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	u, r, tn := "/api/v1/users/", "/api/v1/roles/", "/api/v1/tenants/"+azTenant
	routes := []struct{ method, path, perm string }{
		{"GET", "/api/v1/users", p.Users.View},
		{"GET", "/api/v1/users/search?q=ab", p.Crm.Leads.Assign},
		{"GET", "/api/v1/tenants?slug=acme", p.Tenants.View},
		{"GET", u + azOther, p.Users.View},
		{"GET", u + azOther + "/reporting-history", p.Users.View},
		{"PATCH", u + azOther + "/profile", p.Users.Update},
		{"POST", u + azOther + "/switch-offs", p.Users.Deactivate},
		{"POST", u + azOther + "/departures", p.Users.Deactivate},
		{"POST", u + azOther + "/reactivate", p.Users.Reactivate},
		{"POST", "/api/v1/users/activations", p.Users.Reactivate},
		{"POST", "/api/v1/users/bulk", p.Users.Import},
		{"POST", u + azOther + "/roles", p.Roles.Assign},
		{"DELETE", u + azOther + "/roles/" + azRole, p.Roles.Revoke},
		{"PATCH", u + azOther + "/permission-overrides", p.Users.UpdatePermissions},
		{"PUT", u + azOther + "/manager", p.Users.Update},
		{"DELETE", u + azOther + "/manager", p.Users.Update},
		{"POST", "/api/v1/users", p.Users.Create},
		{"GET", "/api/v1/roles", p.Roles.View},
		{"GET", r + azRole, p.Roles.View},
		{"POST", "/api/v1/roles", p.Roles.Create},
		{"PATCH", r + azRole, p.Roles.Update},
		{"PUT", r + azRole + "/permissions", p.Roles.Update},
		{"POST", r + azRole + "/permissions/grant", p.Roles.Update},
		{"POST", r + azRole + "/permissions/revoke", p.Roles.Update},
		{"PATCH", r + azRole + "/parent", p.Roles.Update},
		{"POST", r + azRole + "/deactivate", p.Roles.Manage},
		{"POST", r + azRole + "/reactivate", p.Roles.Manage},
		{"GET", tn, p.Tenants.View},
		{"PATCH", tn + "/profile", p.Tenants.Update},
		{"PATCH", tn + "/statutory", p.Tenants.Update},
		{"PATCH", tn + "/admin-contact", p.Tenants.Update},
		{"PATCH", tn + "/settings", p.Tenants.UpdateSettings},
		{"PATCH", tn + "/display-preferences", p.Tenants.Update},
		{"GET", tn + "/audit/events", p.Tenants.ViewAudit},
	}
	for _, rt := range routes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			t.Parallel()
			if rec := azServe(t, azClaims(), rt.method, rt.path, "{}"); rec.Code != http.StatusForbidden {
				t.Errorf("member without %s: status %d, want 403", rt.perm, rec.Code)
			}
			if permission.IsPlatformManagedRole(rt.perm) {
				// Owner ruling 2026-11-25: no company member creates, edits or deletes a role, whatever
				// they hold, tenant.admin included. A platform operator acting in the company does.
				if rec := azServe(t, azClaims(rt.perm), rt.method, rt.path, "{}"); rec.Code != http.StatusForbidden {
					t.Errorf("company member holding %s: status %d, want 403 (platform-managed)", rt.perm, rec.Code)
				}
				if rec := azServe(t, azClaims(p.Meta.TenantAdmin), rt.method, rt.path, "{}"); rec.Code != http.StatusForbidden {
					t.Errorf("company tenant.admin on %s: status %d, want 403 (platform-managed)", rt.perm, rec.Code)
				}
				if rec := azServe(t, bodyImpersonating(p.Meta.TenantAdmin), rt.method, rt.path, "{}"); !gatePassed(rec.Code) {
					t.Errorf("platform operator in the company: status %d, want gate pass (body %s)", rec.Code, rec.Body.String())
				}
				return
			}
			// A reactivation issues a temporary password (re-review 2 RR2-C1): past the route's
			// gate the command asks identity.users.update too, as for a reset.
			holder := []string{rt.perm}
			if strings.HasSuffix(rt.path, "/reactivate") && rt.perm == p.Users.Reactivate {
				holder = append(holder, p.Users.Update)
			}
			if rec := azServe(t, azClaims(holder...), rt.method, rt.path, "{}"); !gatePassed(rec.Code) {
				t.Errorf("holder of %s: status %d, want gate pass (body %s)", rt.perm, rec.Code, rec.Body.String())
			}
			if rec := azServe(t, azClaims(p.Meta.TenantAdmin), rt.method, rt.path, "{}"); !gatePassed(rec.Code) {
				t.Errorf("tenant.admin: status %d, want gate pass (body %s)", rec.Code, rec.Body.String())
			}
		})
	}
}

// GET /users/names resolves names for attribution: a member who can read any record that carries an
// actor stamp passes the gate (ADR 0076 V11, "anyone who can see the record"); one who can read none
// does not.
func TestRouteAuthz_MemberNamesNeedAReadablePartOfTheCompany(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	path := "/api/v1/users/names?ids=" + azOther
	if rec := azServe(t, azClaims(), "GET", path, ""); rec.Code != http.StatusForbidden {
		t.Errorf("member with no permission: status %d, want 403", rec.Code)
	}
	if rec := azServe(t, azClaims(p.Roles.View), "GET", path, ""); rec.Code != http.StatusForbidden {
		t.Errorf("member who reads no record: status %d, want 403", rec.Code)
	}
	for _, perm := range []string{p.Crm.Leads.Read, p.Tasks.WorkItems.Read, p.Orders.Orders.Read, p.Orders.Quotations.Read, p.Dispatch.ConsignmentNotes.Read, p.Inventory.Stock.Read, p.Users.View, p.Tenants.View} {
		if rec := azServe(t, azClaims(perm), "GET", path, ""); !gatePassed(rec.Code) {
			t.Errorf("holder of %s: status %d, want gate pass (body %s)", perm, rec.Code, rec.Body.String())
		}
	}
	// the literal route wins over {userId}: it is never read as a member id
	if rec := azServe(t, azClaims(p.Crm.Leads.Read), "GET", "/api/v1/users/names", ""); strings.Contains(rec.Body.String(), "invalid_user_id") {
		t.Errorf("GET /users/names was routed to GET /users/{userId}: %s", rec.Body.String())
	}
}

func TestRouteAuthz_SelfServiceAndSelfTarget(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	u := "/api/v1/users/" + azSelf
	for _, rt := range []struct{ method, path string }{{"GET", u}, {"GET", u + "/reporting-history"}, {"PATCH", u + "/profile"}} {
		if rec := azServe(t, azClaims(), rt.method, rt.path, "{}"); !gatePassed(rec.Code) {
			t.Errorf("self %s %s: status %d, want gate pass", rt.method, rt.path, rec.Code)
		}
	}
	// Self-target is refused by the authority policy inside each command
	// (ADR 0069), so the routes run over real handlers on fakes.
	a := selfTargetApp(t)
	manager := `{"manager_id":"` + azOther + `"}`
	for _, rt := range []struct{ method, path, body string }{
		{"POST", u + "/switch-offs", `{"reason":"self lockout attempt"}`}, {"POST", u + "/departures", `{"reason":"self lockout attempt"}`},
		{"POST", u + "/reactivate", ""},
		{"POST", u + "/roles", `{"role_id":"` + azRole + `"}`},
		{"DELETE", u + "/roles/" + azRole, ""}, {"PATCH", u + "/permission-overrides", `{"granted":[],"revoked":[],"overrides_version":"x"}`},
		{"PUT", u + "/manager", manager}, {"DELETE", u + "/manager", ""},
	} {
		rec := azServeApp(t, a, bodyAdminClaims(p.Meta.TenantAdmin), rt.method, rt.path, rt.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "self_modification_forbidden") {
			t.Errorf("self-target %s %s: status %d body %s, want 403 self_modification_forbidden", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
}

// selfTargetApp wires the seven authority commands over fakes holding the
// caller's own membership (azSelf), a peer (azOther) and a role (azRole).
func selfTargetApp(t *testing.T) app.Application {
	t.Helper()
	mems := membershiptest.NewFakeRepository()
	const adminLite = "0190a000-0000-7000-8000-0000000000ad"
	for _, id := range []string{azSelf, azOther} {
		m, err := membership.New(memberid.ID(id), person.ID(id), tenancy.ID(azTenant), "", bodyNow)
		if err != nil {
			t.Fatalf("membership.New: %v", err)
		}
		if id == azSelf {
			// The caller is a rank-Admin member holding only tasks.work_items.reassign: the facts the
			// commands re-read for the acting member (rank 10, one permission).
			if err := m.AssignRole(role.ID(adminLite), bodyNow); err != nil {
				t.Fatalf("AssignRole: %v", err)
			}
		}
		if err := mems.Add(t.Context(), m); err != nil {
			t.Fatalf("mems.Add: %v", err)
		}
	}
	roles := roletest.NewFakeRepository()
	r, err := role.New(role.ID(azRole), tenancy.ID(azTenant), "Rep", false, 60, false, bodyNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := roles.Add(t.Context(), r); err != nil {
		t.Fatalf("roles.Add: %v", err)
	}
	lite, err := role.New(role.ID(adminLite), tenancy.ID(azTenant), "Admin Lite", false, role.HierarchyLevelAdmin, false, bodyNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := lite.GrantPermission(permission.FromConstant(permission.IdentityPermissions.Tasks.WorkItems.Reassign), bodyNow); err != nil {
		t.Fatalf("GrantPermission: %v", err)
	}
	if err := roles.Add(t.Context(), lite); err != nil {
		t.Fatalf("roles.Add: %v", err)
	}
	now := func() time.Time { return bodyNow }
	var a app.Application
	a.Commands.SwitchOffUser = command.NewSwitchOffUserHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, command.NewEmailChangeLeavers(emailchangetest.NewFakeRepository()), now)
	a.Commands.MarkMemberLeft = command.NewMarkMemberLeftHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, command.NewEmailChangeLeavers(emailchangetest.NewFakeRepository()), now)
	a.Commands.ReactivateUser = command.NewReactivateUserHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), everyAttempt{}, now)
	a.Commands.AssignUserRole = command.NewAssignUserRoleHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, command.NewEmailChangeRerouter(emailchangetest.NewFakeRepository()), now)
	a.Commands.RevokeUserRole = command.NewRevokeUserRoleHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, now)
	a.Commands.ReplaceUserPermissionOverrides = command.NewReplaceUserPermissionOverridesHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, now)
	a.Commands.AssignUserManager = command.NewAssignUserManagerHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, membershiptest.NewFakeReportingHistory(), now)
	a.Commands.RemoveUserManager = command.NewRemoveUserManagerHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, membershiptest.NewFakeReportingHistory(), now)
	a.Commands.ReplaceRolePermissions = command.NewReplaceRolePermissionsHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, now)
	a.Commands.GrantRolePermission = command.NewGrantRolePermissionHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, now)
	a.Commands.RevokeRolePermission = command.NewRevokeRolePermissionHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, now)
	a.Queries.GetUser = query.NewGetUserHandler(mems, bodyPersons{})
	a.Queries.GetUserOverrides = query.NewGetUserOverridesHandler(mems, roles, bodyPersons{}, now)
	return a
}

func TestRouteAuthz_GrantBeyondAuthorityRejected(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	// Override escalation is decided by the authority policy inside the command
	// (authority_commands_test, membership_rank_http_test); role edits are decided
	// the same way (role_management_test, role_authority_http_test) and reach it
	// here through the real handlers: a caller holding only roles.update confers
	// nothing it does not hold.
	a := selfTargetApp(t)
	claims := bodyImpersonating(p.Roles.Update)
	for _, rt := range []struct{ method, path, body string }{
		{"POST", "/api/v1/roles/" + azRole + "/permissions/grant", `{"permission":"identity.users.view"}`},
		{"PUT", "/api/v1/roles/" + azRole + "/permissions", `{"permissions":["identity.users.view"]}`},
	} {
		rec := azServeApp(t, a, claims, rt.method, rt.path, rt.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "grant_exceeds_authority") {
			t.Errorf("role escalation %s %s: %d %s, want 403 grant_exceeds_authority", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
}

// capabilitiesApp wires the real cached capabilities query over empty fakes:
// enrichment returns membership-not-found, so the handler takes the documented
// degraded (JWT-only) path and still answers 200.
func capabilitiesApp(t *testing.T) app.Application {
	t.Helper()
	store := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{L1MaxItems: 100, L2: cli, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(hc.Close)
	mems := membershiptest.NewFakeRepository()
	inner := query.NewGetCapabilitiesHandler(persontest.NewFakeRepository(), mems, roletest.NewFakeRepository())
	companies := tenanttest.NewFakeRepository()
	addAcme(t, companies)
	var a app.Application
	a.Queries.GetCapabilities = query.NewCachedGetCapabilitiesHandler(inner, hc, mems)
	a.Queries.GetOwnPasswordPolicy = query.NewGetOwnPasswordPolicyHandler(companies)
	return a
}

func TestCapabilities_ExposesEffectivePermissions(t *testing.T) {
	t.Parallel()
	a := capabilitiesApp(t)
	rec := azServeApp(t, a, azClaims(permission.IdentityPermissions.Meta.TenantAdmin), "GET", "/api/v1/auth/me/capabilities", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("capabilities: %d %s", rec.Code, rec.Body.String())
	}
	var dto struct {
		EffectivePermissions []string `json:"effective_permissions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !slices.Contains(dto.EffectivePermissions, permission.IdentityPermissions.Users.View) {
		t.Errorf("effective_permissions missing identity.users.view: %v", dto.EffectivePermissions)
	}
}

// Impersonation mints a tenant.admin token for any tenant, so its three routes
// need their own permission: platform.tenants.manage (who may edit tenants)
// opens none of them, and tenant.admin never does.
func TestRouteAuthz_ImpersonationNeedsItsOwnPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	operator := func(perms ...string) *jwt.Claims {
		c := azClaims(perms...)
		c.TenantSlug, c.IsPlatform = authn.PlatformTenantSlug, true
		return c
	}
	body := `{"target_tenant_id":"` + azOther + `","reason":"support ticket 4711"}`
	for _, rt := range []struct{ method, path, body string }{
		{"POST", "/api/v1/platform/impersonation/sessions", body},
		{"GET", "/api/v1/platform/impersonation/sessions", ""},
	} {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			t.Parallel()
			for name, c := range map[string]*jwt.Claims{
				"no permission":               operator(),
				"platform.tenants.manage":     operator(p.Platform.TenantsManage),
				"platform.users.manage":       operator(p.Platform.UsersManage, p.Platform.RolesManage),
				"tenant.admin of the tenant":  azClaims(p.Meta.TenantAdmin),
				"platform.impersonation only": azClaims(p.Platform.ImpersonationManage), // not a platform-tenant operator
			} {
				if rec := azServe(t, c, rt.method, rt.path, rt.body); rec.Code != http.StatusForbidden {
					t.Errorf("%s: status %d, want 403 (body %s)", name, rec.Code, rec.Body.String())
				}
			}
			if rec := azServe(t, operator(p.Platform.ImpersonationManage), rt.method, rt.path, rt.body); !gatePassed(rec.Code) {
				t.Errorf("platform operator holding platform.impersonation.manage: status %d, want gate pass (body %s)", rec.Code, rec.Body.String())
			}
		})
	}
}

// An operator must not globally suspend or edit their OWN person:
// DenySelfPerson sits inside the platform gate on the four mutating person
// routes. Reads and other people stay open; a super user is exempt.
func TestRouteAuthz_PlatformPersonMutations_DenySelf(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	const otherPerson = "0190a000-0000-7000-8000-0000000000ee"
	selfPerson := azClaims().Subject
	operator := func(super bool, perms ...string) *jwt.Claims {
		c := azClaims(perms...)
		c.TenantSlug, c.IsPlatform, c.IsSuperUser = authn.PlatformTenantSlug, true, super
		return c
	}
	for _, rt := range []struct{ method, suffix, perm string }{
		{"PATCH", "/profile", p.Platform.UsersManage},
		{"POST", "/global-suspend", p.Platform.UsersManage},
		{"POST", "/lift-global-suspension", p.Platform.UsersManage},
	} {
		t.Run(rt.method+" "+rt.suffix, func(t *testing.T) {
			t.Parallel()
			base := "/api/v1/platform/persons/"
			rec := azServe(t, operator(false, rt.perm), rt.method, base+selfPerson+rt.suffix, "{}")
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "self_modification_forbidden") {
				t.Errorf("own person: %d %s, want 403 self_modification_forbidden", rec.Code, rec.Body.String())
			}
			rec = azServe(t, operator(false, rt.perm), rt.method, base+strings.ToUpper(selfPerson)+rt.suffix, "{}")
			if rec.Code != http.StatusForbidden {
				t.Errorf("own person, upper-case spelling: %d, want 403", rec.Code)
			}
			if rec := azServe(t, operator(false, rt.perm), rt.method, base+otherPerson+rt.suffix, "{}"); !gatePassed(rec.Code) {
				t.Errorf("another person: %d %s, want gate pass", rec.Code, rec.Body.String())
			}
			if rec := azServe(t, operator(true), rt.method, base+selfPerson+rt.suffix, "{}"); !gatePassed(rec.Code) {
				t.Errorf("super user on own person: %d %s, want gate pass", rec.Code, rec.Body.String())
			}
		})
	}
}

// capabilities rank/tier come from the rank claim via the same Actor the
// policy uses; an absent claim (old token) reads as rank 99 / tier user.
func TestCapabilities_RankAndTier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		rank     *int
		wantRank int
		wantTier string
	}{
		{"owner", capRank(0), 0, "owner"},
		{"admin", capRank(10), 10, "admin"},
		{"senior manager", capRank(15), 15, "manager"},
		{"manager", capRank(20), 20, "manager"},
		{"team lead", capRank(30), 30, "team_lead"},
		{"user", capRank(50), 50, "user"},
		{"none", capRank(99), 99, "user"},
		{"absent claim", nil, 99, "user"},
		{"out of range clamps to none", capRank(-3), 99, "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := azClaims(permission.IdentityPermissions.Meta.TenantAdmin)
			c.Rank = tc.rank
			rec := azServeApp(t, capabilitiesApp(t), c, "GET", "/api/v1/auth/me/capabilities", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("capabilities: %d %s", rec.Code, rec.Body.String())
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatalf("decode: %v", err)
			}
			var dto struct {
				Rank *int   `json:"rank"`
				Tier string `json:"tier"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if _, ok := raw["rank"]; !ok || dto.Rank == nil || *dto.Rank != tc.wantRank || dto.Tier != tc.wantTier {
				t.Errorf("rank/tier = %v/%q, want %d/%q (body %s)", dto.Rank, dto.Tier, tc.wantRank, tc.wantTier, rec.Body.String())
			}
		})
	}
}

func capRank(n int) *int { return &n }

// Owner ruling 2026-11-21: POST /users answers 403 at the gate for a member below
// the Administrator tier who holds identity.users.create (a stale grant) or
// tenant.admin conferred on a manager.
func TestRouteAuthz_AddUserIsRefusedBelowTheAdministratorTier(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, rank := range []int{11, 15, 20, 30, 50, 99} {
		for _, perm := range []string{p.Users.Create, p.Meta.TenantAdmin} {
			c := azClaims(perm)
			c.Rank = &rank
			if rec := azServe(t, c, "POST", "/api/v1/users", "{}"); rec.Code != http.StatusForbidden {
				t.Errorf("rank %d holding %s: status %d, want 403 (body %s)", rank, perm, rec.Code, rec.Body.String())
			}
		}
	}
	noRank := azClaims(p.Users.Create)
	noRank.Rank = nil
	if rec := azServe(t, noRank, "POST", "/api/v1/users", "{}"); rec.Code != http.StatusForbidden {
		t.Errorf("a token without a rank claim: status %d, want 403", rec.Code)
	}
}

// route_spec_test.go — TestArch_ guard preventing drift between the
// Identity Go HTTP route table and api/openapi.yaml.
//
// Per ADR 0050: the OpenAPI spec is the canonical contract (ADR 0046);
// the Go routes MUST match it exactly under identity-owned prefixes.
// This arch test is the gate.
//
// Two failure modes caught:
//
//   - code orphans: a `mux.Handle("METHOD /api/v1/...", h)` registration
//     with no matching operation in api/openapi.yaml. Either add the
//     spec entry OR remove the route.
//   - spec orphans: an operation in api/openapi.yaml with no matching
//     mux.Handle in code. Either ship the handler OR remove the spec
//     entry.
//
// Scope: identity-owned prefixes only. Sibling bounded contexts
// (Platform, Inventory, CRM) ship their own per-module
// route_spec_test.go (ADR 0050 — drift gates are PER-MODULE since each
// module owns its corner of the URL space). Infrastructure routes
// (`GET /`, `GET /favicon.ico`, `GET /docs`, `GET /openapi.yaml`)
// live OUTSIDE the spec on purpose — they're cross-cutting, not
// product API surface — and don't appear under any owned prefix.
//
// History: pre-Wave-9, the spec was authored once in Wave 5 and
// promptly diverged from later route additions (Wave 4 impersonation
// added `POST /v1/platform/impersonation/sessions`; Wave 3 added
// `GET /v1/platform/persons?email=`). No CI gate. This test is the
// gate.

// codeRoutesPaths are the source files whose mux.Handle calls are the
// code-side truth for the IDENTITY drift gate. Other modules ship
// their OWN route_spec_test.go (platform, inventory, crm) — drift
// gates are PER-MODULE per ADR 0050 since each module owns its
// corner of the URL space.
var codeRoutesPaths = []string{
	"http.go",
	"import_http.go",
	"employee_documents_http.go",
	// Record search registers under the /api/v1/search namespace this gate covers.
	"../../search/ports/http.go",
}

// specPath is the canonical OpenAPI spec.
const specPath = "../../../api/openapi.yaml"

// identityOwnedPrefixes are the URL prefixes THIS module owns. Each
// prefix is a leading substring (treated as a prefix that ALSO matches
// the bare prefix itself when the spec/code uses it as a complete path).
// Mirror of platform's platformOwnedPrefixes shape (ADR 0050 canon —
// positive prefix matching, not negative filtering of other modules).
//
// Adding a new identity-owned sub-resource means appending its prefix
// here AND adding the spec entry — the drift gate then enforces both
// directions for the new namespace.
var identityOwnedPrefixes = []string{
	"/api/v1/auth",
	"/api/v1/sessions",
	"/api/v1/tenants",
	"/api/v1/users",
	"/api/v1/roles",
	"/api/v1/role-hierarchy",
	"/api/v1/permissions",
	"/api/v1/permission-requests",
	"/api/v1/search",
	// Identity-owned slices under the shared /platform/ namespace.
	// Sibling slices (unverified-contacts, marketplace, lead-credits)
	// belong to the Platform module and are covered by its own gate.
	"/api/v1/platform/tenants",
	"/api/v1/platform/persons",
	"/api/v1/platform/impersonation",
	"/api/v1/platform/stats",
}

// matchesOwnedPrefix reports whether p falls under one of the
// identityOwnedPrefixes namespaces (treats "/foo" as covering "/foo"
// + "/foo/...").
func matchesOwnedPrefix(p string) bool {
	for _, pref := range identityOwnedPrefixes {
		if p == pref || strings.HasPrefix(p, pref+"/") || strings.HasPrefix(p, pref) {
			return true
		}
	}
	return false
}

// routeKey is the canonical (METHOD, PATH) tuple used for set-diffing.
type routeKey struct {
	method string
	path   string
}

func (r routeKey) String() string { return r.method + " " + r.path }

// TestArch_RouteHasSpecOperation walks every mux.Handle registration
// under internal/identity/ports/http.go + every operation in
// api/openapi.yaml, restricted to identity-owned prefixes, and asserts
// the two sets are equal.
func TestArch_RouteHasSpecOperation(t *testing.T) {
	t.Parallel()

	var codeRoutes []routeKey
	for _, p := range codeRoutesPaths {
		got, err := extractCodeRoutes(p)
		if err != nil {
			t.Fatalf("extract code routes from %s: %v", p, err)
		}
		codeRoutes = append(codeRoutes, got...)
	}

	specRoutes, err := extractSpecRoutes(specPath)
	if err != nil {
		t.Fatalf("extract spec routes: %v", err)
	}

	codeSet := make(map[routeKey]struct{}, len(codeRoutes))
	for _, r := range codeRoutes {
		codeSet[r] = struct{}{}
	}
	specSet := make(map[routeKey]struct{}, len(specRoutes))
	for _, r := range specRoutes {
		specSet[r] = struct{}{}
	}

	var codeOrphans, specOrphans []routeKey
	for r := range codeSet {
		if _, ok := specSet[r]; !ok {
			codeOrphans = append(codeOrphans, r)
		}
	}
	for r := range specSet {
		if _, ok := codeSet[r]; !ok {
			specOrphans = append(specOrphans, r)
		}
	}

	slices.SortFunc(codeOrphans, func(a, b routeKey) int { return strings.Compare(a.String(), b.String()) })
	slices.SortFunc(specOrphans, func(a, b routeKey) int { return strings.Compare(a.String(), b.String()) })

	if len(codeOrphans) == 0 && len(specOrphans) == 0 {
		return
	}

	t.Logf("OpenAPI ↔ Identity code-route drift detected (per ADR 0050).")
	t.Logf("Total: %d code routes, %d spec operations under identity-owned prefixes %v",
		len(codeSet), len(specSet), identityOwnedPrefixes)
	if len(codeOrphans) > 0 {
		t.Logf("\n%d route(s) in code but missing from api/openapi.yaml:", len(codeOrphans))
		for _, r := range codeOrphans {
			t.Errorf("  CODE→ %s — add an operation to api/openapi.yaml or remove the mux.Handle", r)
		}
	}
	if len(specOrphans) > 0 {
		t.Logf("\n%d operation(s) in api/openapi.yaml but not registered in code:", len(specOrphans))
		for _, r := range specOrphans {
			t.Errorf("  SPEC→ %s — register the route in ports.AddRoutes or remove the spec entry", r)
		}
	}
}

// extractCodeRoutes parses http.go via go/parser and pulls every
// `mux.Handle("METHOD /api/v1/...", h)` literal. Restricted to
// identity-owned prefixes; infrastructure routes (/, /favicon.ico,
// /docs, /openapi.yaml) are out of scope by design.
func extractCodeRoutes(path string) ([]routeKey, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}

	var out []routeKey
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		// Match `<x>.Handle(string-literal, _)` shape — the receiver name
		// doesn't matter (could be `mux`, `m`, etc.) as long as the method
		// name is "Handle" and the first arg is a string literal.
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel == nil || sel.Sel.Name != "Handle" || len(call.Args) < 1 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		// Strip the surrounding quotes from the Go string literal.
		raw := strings.Trim(lit.Value, "\"`")
		method, p, found := strings.Cut(raw, " ")
		if !found {
			return true
		}
		if !matchesOwnedPrefix(p) {
			return true
		}
		out = append(out, routeKey{method: method, path: p})
		return true
	})
	return out, nil
}

// extractSpecRoutes parses the OpenAPI YAML + extracts every
// (METHOD, /api/v1/...) operation. The spec's top-level `paths:` map
// keys are the paths; each child key is a verb (lowercase).
func extractSpecRoutes(path string) ([]routeKey, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(absPath) //nolint:gosec // arch-test fixture path
	if err != nil {
		return nil, err
	}

	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}

	verbs := map[string]struct{}{
		"get": {}, "post": {}, "put": {}, "patch": {}, "delete": {},
		"head": {}, "options": {}, "trace": {},
	}

	var out []routeKey
	for specPath, ops := range spec.Paths {
		if !matchesOwnedPrefix(specPath) {
			continue
		}
		for verb := range ops {
			if _, ok := verbs[strings.ToLower(verb)]; !ok {
				continue
			}
			out = append(out, routeKey{
				method: strings.ToUpper(verb),
				path:   specPath,
			})
		}
	}
	return out, nil
}

// The slug lookup decides with ONE permission decision in the resolved tenant
// (authn.SatisfiesInTenant): identity.tenants.view in the caller's own tenant,
// or the platform.tenants.view equivalent for an operator. Ids compare as UUID
// values, never as raw strings.
func TestSlugLookups_DecideViaSatisfiesInTenant(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	repo := tenanttest.NewFakeRepository()
	s, err := slug.New("acme")
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	addr, _ := email.New("admin@example.test") // arch-test:ignore-err - fixed literal
	tn, err := tenant.New(tenancy.ID(azTenant), s, "Acme Pharma Pvt Ltd", "Acme", addr, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	if err := repo.Add(t.Context(), tn); err != nil {
		t.Fatalf("Add: %v", err)
	}
	var a app.Application
	a.Queries.GetTenantBySlug = query.NewGetTenantBySlugHandler(repo, companylicencetest.NewFakeRepository(), lookupClock)

	operator := func(perms ...string) *jwt.Claims {
		c := azClaims(perms...)
		c.TenantID, c.TenantSlug, c.IsPlatform = azOther, authn.PlatformTenantSlug, true
		return c
	}
	upper := azClaims(p.Tenants.View)
	upper.TenantID = strings.ToUpper(azTenant)
	foreign := azClaims(p.Tenants.View)
	foreign.TenantID = azOther

	for _, tc := range []struct {
		name    string
		claims  *jwt.Claims
		visible bool
	}{
		{"own tenant with tenants.view", azClaims(p.Tenants.View), true},
		{"own tenant, upper-case claim spelling", upper, true},
		{"tenant.admin of own tenant", azClaims(p.Meta.TenantAdmin), true},
		{"operator with platform.tenants.view", operator(p.Platform.TenantsView), true},
		{"other tenant's member", foreign, false},
		{"operator without platform.tenants.view", operator(p.Tenants.View), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := azServeApp(t, a, tc.claims, "GET", "/api/v1/tenants?slug=acme", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("list by slug: %d %s", rec.Code, rec.Body.String())
			}
			var list struct {
				Tenants []json.RawMessage `json:"tenants"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if (len(list.Tenants) == 1) != tc.visible {
				t.Errorf("list: %d tenants, visible want %v", len(list.Tenants), tc.visible)
			}
		})
	}
}

func lookupClock() time.Time { return time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC) }

// A malformed statutory id or contact detail is the caller's mistake: 422
// validation_failed with a per-field entry, never a 500.
func TestTenantMutations_ValueObjectErrorsAre422WithTheField(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	const (
		goodGST = "27AAPFU0939F1ZV"
		goodPAN = "AAPFU0939F"
	)
	statutory := func(g, p string) string {
		b, _ := json.Marshal(map[string]string{"gst_number": g, "pan_number": p}) // arch-test:ignore-err - fixed shape
		return string(b)
	}
	contactWith := func(phone string, addr map[string]string) string {
		b, _ := json.Marshal(map[string]any{"phone": phone, "address": addr}) // arch-test:ignore-err - fixed shape
		return string(b)
	}
	goodAddr := func(over map[string]string) map[string]string {
		m := map[string]string{
			"street": "1 Main Rd", "city": "Pune", "district": "Pune", "state": "Maharashtra", "state_code": "MH", "pincode": "411001",
		}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	const goodPhone = "+919812345678"
	cases := []struct {
		name, path, body, field, code string
	}{
		{"gst", "statutory", statutory("not-a-gstin", goodPAN), "gst_number", "invalid_gstin"},
		{"pan", "statutory", statutory(goodGST, "nope"), "pan_number", "invalid_pan"},
		{"phone", "admin-contact", contactWith("12345", goodAddr(nil)), "phone", "invalid_phone"},
		{"postal pincode shape", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"pincode": "12"})), "address.pincode", "invalid_pincode"},
		{"postal pincode leading zero", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"pincode": "012345"})), "address.pincode", "invalid_pincode"},
		{"postal pincode blank", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"pincode": ""})), "address.pincode", "required"},
		{"postal street blank", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"street": ""})), "address.street", "required"},
		{"postal street too long", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"street": strings.Repeat("x", 201)})), "address.street", "too_long"},
		{"postal city blank", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"city": ""})), "address.city", "required"},
		{"postal city too long", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"city": strings.Repeat("x", 81)})), "address.city", "too_long"},
		{"postal district too long", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"district": strings.Repeat("x", 81)})), "address.district", "too_long"},
		{"postal state blank", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"state": ""})), "address.state", "required"},
		{"postal state too long", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"state": strings.Repeat("x", 81)})), "address.state", "too_long"},
		{"postal state code too long", "admin-contact", contactWith(goodPhone, goodAddr(map[string]string{"state_code": "KARNT"})), "address.state_code", "too_long"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := tenanttest.NewFakeRepository()
			var a app.Application
			a.Commands.UpdateTenantStatutory = command.NewUpdateTenantStatutoryHandler(repo, time.Now)
			a.Commands.UpdateTenantAdminContact = command.NewUpdateTenantAdminContactHandler(repo, time.Now)
			rec := azServeApp(t, a, azClaims(p.Tenants.Update), "PATCH", "/api/v1/tenants/"+azTenant+"/"+tc.path, tc.body)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status %d %s, want 422", rec.Code, rec.Body.String())
			}
			var er ports.ErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if er.Error != ports.ErrCodeValidationFailed {
				t.Errorf("code %q, want validation_failed", er.Error)
			}
			if got := er.Errors[tc.field]; len(got) != 1 || got[0] != tc.code {
				t.Errorf("errors[%q] = %v, want [%s] (all: %v)", tc.field, got, tc.code, er.Errors)
			}
			if len(er.Errors) != 1 {
				t.Errorf("errors has %d keys, want exactly the one: %v", len(er.Errors), er.Errors)
			}
			assertNoSentence(t, er.Errors)
		})
	}
}

// assertNoSentence fails when a value in an errors map holds a space: a code is
// one token (snake_case), a sentence cannot be translated or matched by a client.
func assertNoSentence(t *testing.T, errs map[string][]string) {
	t.Helper()
	for field, codes := range errs {
		for _, c := range codes {
			if c == "" || strings.ContainsAny(c, " \t\n") {
				t.Errorf("errors[%q] holds %q: a field error must be a stable code, not a sentence", field, c)
			}
		}
	}
}

// The permission-override conflict answers `revoked: [also_granted]`: a code,
// never a sentence naming the permission.
func TestUserPermissionOverrides_ConflictIsACode(t *testing.T) {
	t.Parallel()
	pm := permission.IdentityPermissions
	body := `{"granted":["` + pm.Roles.Update + `"],"revoked":["` + pm.Roles.Update + `"],"overrides_version":"x"}`
	rec := azServeApp(t, selfTargetApp(t), bodyAdminClaims(pm.Meta.TenantAdmin), "PATCH",
		"/api/v1/users/"+azOther+"/permission-overrides", body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d %s, want 422", rec.Code, rec.Body.String())
	}
	var er ports.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if er.Error != ports.ErrCodeValidationFailed {
		t.Errorf("code %q, want validation_failed", er.Error)
	}
	if got := er.Errors["revoked"]; len(got) != 1 || got[0] != "also_granted" {
		t.Errorf("errors[revoked] = %v, want [also_granted]", got)
	}
	assertNoSentence(t, er.Errors)
}

// The other tenant mutation routes already map their invalid input (it wraps
// tenant.ErrInvalid); pin that none of them falls through to 500.
func TestTenantMutations_OtherInvalidInputIsNever500(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	cases := []struct {
		name, method, path, body string
		perm                     string
	}{
		{"settings", "PATCH", "settings", `{"password_policy":{"min_length":1,"require_uppercase":true,"require_lowercase":true,"require_digit":true,"require_symbol":true,"max_failed_attempts":5,"lockout_minutes":15}}`, p.Tenants.UpdateSettings},
		{"display preferences", "PATCH", "display-preferences", `{"locale":"!!","time_zone":"Asia/Kolkata","date_format":"DD/MM/YYYY","currency":"INR"}`, p.Tenants.Update},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := tenanttest.NewFakeRepository()
			var a app.Application
			a.Commands.UpdateTenantSettings = command.NewUpdateTenantSettingsHandler(repo, time.Now)
			a.Commands.UpdateTenantDisplayPreferences = command.NewUpdateTenantDisplayPreferencesHandler(repo, time.Now)
			rec := azServeApp(t, a, azClaims(tc.perm), tc.method, "/api/v1/tenants/"+azTenant+"/"+tc.path, tc.body)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status %d %s, want 422", rec.Code, rec.Body.String())
			}
		})
	}
}

// statusPersons is bodyPersons that also answers the batched read of a list page.
type statusPersons struct{ bodyPersons }

func (s statusPersons) GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	out := make(map[person.ID]*person.Person, len(ids))
	for _, id := range ids {
		p, err := s.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, nil
}

var statusListNow = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

func statusListApp(t *testing.T, repo *membershiptest.FakeRepository, reader query.HandoverReader) app.Application {
	t.Helper()
	var a app.Application
	a.Queries.ListUsersPaged = query.NewListUsersPagedHandler(repo, statusPersons{})
	a.Queries.CountUsersByStatus = query.NewCountUsersByStatusHandler(repo)
	a.Queries.GetUser = query.NewGetUserHandler(repo, statusPersons{})
	a.Queries.GetHandover = query.NewGetHandoverHandler(reader, func() time.Time { return statusListNow })
	a.Queries.GetHandovers = query.NewGetHandoversHandler(reader, func() time.Time { return statusListNow })
	return a
}

func TestListUsers_StatusParameter(t *testing.T) {
	t.Parallel()
	repo := membershiptest.NewFakeRepository()
	newBodyMembership(t, repo, azOther)
	a := statusListApp(t, repo, &handoverProbe{})
	claims := azClaims(permission.IdentityPermissions.Users.View)

	rec := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?status=left", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("?status=left: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		StatusCounts map[string]int `json:"status_counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.StatusCounts["active"] != 1 || body.StatusCounts["inactive"] != 0 || body.StatusCounts["left"] != 0 {
		t.Errorf("status_counts = %v, want active 1, inactive 0, left 0", body.StatusCounts)
	}

	rec = azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?status=deleted", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("?status=deleted: %d, want 400", rec.Code)
	}
	var prob struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prob); err != nil {
		t.Fatal(err)
	}
	if prob.Error != "invalid_status_filter" || prob.Message != "status must be one of active, inactive, left, all" {
		t.Errorf("problem = %+v", prob)
	}
}

// handoverProbe answers a hand-over for every member and counts the single reads.
type handoverProbe struct{ latest int }

func (p *handoverProbe) Latest(_ context.Context, _ tenancy.ID, id memberid.ID) (*query.HandoverView, error) {
	p.latest++
	return &query.HandoverView{ID: "h-" + id.String(), CreatedAt: statusListNow}, nil
}

func (p *handoverProbe) LatestOf(_ context.Context, _ tenancy.ID, ids []memberid.ID) (map[memberid.ID]*query.HandoverView, error) {
	out := map[memberid.ID]*query.HandoverView{}
	for _, id := range ids {
		out[id] = &query.HandoverView{ID: "h-" + id.String(), CreatedAt: statusListNow}
	}
	return out, nil
}

// Pre-flight F10: a hand-over belongs to a member who left; a switched-off member has none.
func TestReadUserDto_HandoverOnlyForLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		move func(*membership.Membership) error
		want bool
	}{
		{"left", func(m *membership.Membership) error {
			return m.MarkLeft("left", membership.HandoverPlan{}, statusListNow)
		}, true},
		{"inactive", func(m *membership.Membership) error { return m.SwitchOff("away", statusListNow) }, false},
		{"active", func(*membership.Membership) error { return nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := membershiptest.NewFakeRepository()
			newBodyMembership(t, repo, azOther)
			m, err := repo.GetByID(t.Context(), tenancy.ID(azTenant), memberid.ID(azOther))
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.move(m); err != nil {
				t.Fatal(err)
			}
			probe := &handoverProbe{}
			a := statusListApp(t, repo, probe)
			claims := azClaims(permission.IdentityPermissions.Users.View)
			one := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users/"+azOther, "")
			if one.Code != http.StatusOK {
				t.Fatalf("GET user: %d %s", one.Code, one.Body.String())
			}
			if got := probe.latest == 1; got != tc.want {
				t.Errorf("single read probed the hand-over = %v, want %v", got, tc.want)
			}
			var dto struct {
				Handover *struct{} `json:"handover"`
			}
			if err := json.Unmarshal(one.Body.Bytes(), &dto); err != nil {
				t.Fatal(err)
			}
			if (dto.Handover != nil) != tc.want {
				t.Errorf("GET user handover present = %v, want %v", dto.Handover != nil, tc.want)
			}
			list := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?status=all", "")
			var page struct {
				Users []struct {
					Handover *struct{} `json:"handover"`
				} `json:"users"`
			}
			if err := json.Unmarshal(list.Body.Bytes(), &page); err != nil || len(page.Users) != 1 {
				t.Fatalf("list: %v %s", err, list.Body.String())
			}
			if (page.Users[0].Handover != nil) != tc.want {
				t.Errorf("list handover present = %v, want %v", page.Users[0].Handover != nil, tc.want)
			}
		})
	}
}

func TestListUsers_ImportIDMustBeAUUID(t *testing.T) {
	t.Parallel()
	a := statusListApp(t, membershiptest.NewFakeRepository(), &handoverProbe{})
	claims := azClaims(permission.IdentityPermissions.Users.View)
	rec := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?import_id=not-a-uuid", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("garbage import_id: %d %s", rec.Code, rec.Body.String())
	}
	var prob struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prob); err != nil {
		t.Fatal(err)
	}
	if prob.Error != "invalid_filter" {
		t.Errorf("code = %q, want invalid_filter", prob.Error)
	}
	rec = azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?import_id=0190a000-0000-7000-8000-0000000000aa", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("a UUID import_id: %d %s", rec.Code, rec.Body.String())
	}
}

func TestListUsers_LeaverScreenFilters(t *testing.T) {
	t.Parallel()
	repo := membershiptest.NewFakeRepository()
	newBodyMembership(t, repo, azOther)
	m, err := repo.GetByID(t.Context(), tenancy.ID(azTenant), memberid.ID(azOther))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AssignManager(memberid.ID(bodyManager), statusListNow); err != nil {
		t.Fatal(err)
	}
	if err := m.SwitchOff("away", statusListNow); err != nil {
		t.Fatal(err)
	}
	a := statusListApp(t, repo, &handoverProbe{})
	claims := azClaims(permission.IdentityPermissions.Users.View)
	for _, q := range []string{"reports_to=nope", "role=nope", "manager=sideways"} {
		rec := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?"+q, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_filter") {
			t.Errorf("?%s: %d %s, want 400 invalid_filter", q, rec.Code, rec.Body)
		}
	}
	// a manager's reports are listed whatever their status unless the caller names one
	for q, want := range map[string]int{"": 1, "&status=active": 0} {
		rec := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?reports_to="+bodyManager+q, "")
		var page ports.ListUsersResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK || len(page.Users) != want {
			t.Errorf("reports_to%s: %d %s, want %d member(s)", q, rec.Code, rec.Body, want)
		}
	}
	// C3-2: the directory search refuses a needle shorter than 2 or longer than 100 characters.
	for q, code := range map[string]string{"a": "search_query_too_short", strings.Repeat("a", 101): "search_query_too_long"} {
		rec := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?q="+q, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), code) {
			t.Errorf("q of %d characters: %d %s, want 400 %s", len(q), rec.Code, rec.Body, code)
		}
	}
}
