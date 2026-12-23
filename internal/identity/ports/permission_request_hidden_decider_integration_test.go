//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// afterCommitUoW runs after once a transaction it ran has committed. It models the interleaving
// ADR 0074 section 2 names, which one HTTP client cannot produce on its own: something changes
// between a decision's commit and the read that composes its answer.
type afterCommitUoW struct {
	pg.UnitOfWork
	after func(ctx context.Context)
}

func (u afterCommitUoW) WithinTx(ctx context.Context, scope pg.TxScope, fn func(ctx context.Context) error) error {
	err := u.UnitOfWork.WithinTx(ctx, scope, fn)
	if err == nil {
		u.after(ctx)
	}
	return err
}

// ADR 0074 section 2, the one exception to "the answer is the GET's body": a decider the GET's
// own visibility rule hides the request from. The view rule reads the caller's own membership
// afresh; when the decider has been deactivated between the decision's commit and that read, the
// decision stands but the rule no longer sees them, so the answer is 204: not the body, not a 404,
// not an error (a retry of a committed decision would be refused anyway). The GET is the same 404
// it is to any stranger.
func TestHTTP_PermissionRequestDecision_HiddenFromADeciderAnswers204(t *testing.T) {
	t.Parallel()
	var (
		mu                       sync.Mutex
		deciderID, deciderTenant string // set once the decider exists; the hook deactivates it after the deny commits
		deactivate               func(ctx context.Context)
	)
	f := hosttest.NewHTTPFixtureCustom(t, time.Now, false, 0, 0, func(w *host.IdentityWiring, pool *pgxpool.Pool) {
		tx := pg.NewTransactor(pool)
		deactivate = func(ctx context.Context) {
			mu.Lock()
			id, tenantID := deciderID, deciderTenant
			mu.Unlock()
			if id == "" {
				return
			}
			err := identitytest.LeaveMembership(ctx, pool, tenancy.ID(tenantID), id)
			if err != nil {
				t.Errorf("hook: deactivate decider: %v", err)
			}
		}
		w.App.Commands.DenyPermissionRequest = command.NewDenyPermissionRequestHandler(
			afterCommitUoW{UnitOfWork: tx, after: func(ctx context.Context) { deactivate(ctx) }},
			adapters.NewAuthorityLockPG(), adapters.NewPermissionRequestRepository(pool, tx),
			adapters.NewMembershipRepository(pool, tx), adapters.NewRoleRepository(pool, tx), adapters.NewPersonRepository(pool, tx),
			time.Now)
	})
	owner := f.RegisterAndLogin(t, "hiddendecider")
	p := permission.IdentityPermissions

	lead := f.CreateMember(t, owner, "lead")
	f.AssignRole(t, owner.AccessToken, lead.MembershipID, f.RoleIDByName(t, owner.AccessToken, hosttest.RolesTenant.TeamLead))
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, f.RoleIDByName(t, owner.AccessToken, hosttest.RolesTenant.SalesExecutive))
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+exec.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: lead.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("exec -> team lead: %d %s", r.Status, r.Body)
	}
	leadTok := f.LoginToken(t, lead.Email, lead.Password)
	execTok := f.LoginToken(t, exec.Email, exec.Password)

	created, id := f.RequestElevation(t, execTok, p.Tasks.WorkItems.Reassign)
	if created.Status != http.StatusCreated {
		t.Fatalf("request elevation: %d %s", created.Status, created.Body)
	}

	// Control: while the decider is a live member the deny answers the body, which proves the
	// 204 below is the view rule at work and not a different failure.
	control, controlID := f.RequestElevation(t, execTok, p.Crm.Leads.ReadAll)
	if control.Status != http.StatusCreated {
		t.Fatalf("request elevation (control): %d %s", control.Status, control.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+controlID+"/deny", leadTok,
		ports.DenyPermissionRequestRequest{DecisionReason: "not now"}); r.Status != http.StatusOK {
		t.Fatalf("control deny: %d %s, want 200 with the body", r.Status, r.Body)
	}

	mu.Lock()
	deciderID, deciderTenant = lead.MembershipID, owner.TenantID
	mu.Unlock()
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+id+"/deny", leadTok,
		ports.DenyPermissionRequestRequest{DecisionReason: "not now"})
	if r.Status != http.StatusNoContent || len(r.Body) != 0 {
		t.Fatalf("deny whose decider is hidden from the request afterwards: %d %q, want 204 and no body", r.Status, r.Body)
	}

	// the decision committed
	g := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, execTok, nil)
	var dto ports.PermissionRequestDto
	if g.Status != http.StatusOK || json.Unmarshal(g.Body, &dto) != nil || dto.State != "denied" {
		t.Fatalf("requester GET after the hidden deny: %d %s, want the request denied", g.Status, g.Body)
	}
}
