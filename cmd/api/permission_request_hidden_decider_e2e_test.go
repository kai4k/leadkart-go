//go:build integration

// arch-test:raw-sql-reason — marks a member as left directly: departure is the member's own route, so
// the proof that a hidden decider cannot see the request has no API path to that state.
// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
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
func TestE2E_PermissionRequestDecision_HiddenFromADeciderAnswers204(t *testing.T) {
	var (
		mu                       sync.Mutex
		deciderID, deciderTenant string // set once the decider exists; the hook deactivates it after the deny commits
		deactivate               func(ctx context.Context)
	)
	f := newE2EFixtureCustom(t, time.Now, false, 0, 0, func(w *identityWiring, pool *pgxpool.Pool) {
		tx := pg.NewTransactor(pool)
		deactivate = func(ctx context.Context) {
			mu.Lock()
			id, tenantID := deciderID, deciderTenant
			mu.Unlock()
			if id == "" {
				return
			}
			err := tx.WithinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE identity.tenant_memberships SET status = 'left', left_at = now() WHERE id = $1`, id)
				return err
			})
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
	owner := f.registerAndLogin(t, "hiddendecider")
	p := permission.IdentityPermissions

	lead := f.createMember(t, owner, "lead")
	f.assignRole(t, owner.AccessToken, lead.membershipID, f.roleIDByName(t, owner.AccessToken, rolesTenant.TeamLead))
	exec := f.createMember(t, owner, "exec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, rolesTenant.SalesExecutive))
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+exec.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: lead.membershipID}); r.status != http.StatusOK {
		t.Fatalf("exec -> team lead: %d %s", r.status, r.body)
	}
	leadTok := f.loginToken(t, lead.email, lead.password)
	execTok := f.loginToken(t, exec.email, exec.password)

	created, id := f.requestElevation(t, execTok, p.Tasks.WorkItems.Reassign)
	if created.status != http.StatusCreated {
		t.Fatalf("request elevation: %d %s", created.status, created.body)
	}

	// Control: while the decider is a live member the deny answers the body, which proves the
	// 204 below is the view rule at work and not a different failure.
	control, controlID := f.requestElevation(t, execTok, p.Crm.Leads.ReadAll)
	if control.status != http.StatusCreated {
		t.Fatalf("request elevation (control): %d %s", control.status, control.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+controlID+"/deny", leadTok,
		ports.DenyPermissionRequestRequest{DecisionReason: "not now"}); r.status != http.StatusOK {
		t.Fatalf("control deny: %d %s, want 200 with the body", r.status, r.body)
	}

	mu.Lock()
	deciderID, deciderTenant = lead.membershipID, owner.TenantID
	mu.Unlock()
	r := f.authedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+id+"/deny", leadTok,
		ports.DenyPermissionRequestRequest{DecisionReason: "not now"})
	if r.status != http.StatusNoContent || len(r.body) != 0 {
		t.Fatalf("deny whose decider is hidden from the request afterwards: %d %q, want 204 and no body", r.status, r.body)
	}

	// the decision committed
	g := f.authedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, execTok, nil)
	var dto ports.PermissionRequestDto
	if g.status != http.StatusOK || json.Unmarshal(g.body, &dto) != nil || dto.State != "denied" {
		t.Fatalf("requester GET after the hidden deny: %d %s, want the request denied", g.status, g.body)
	}
}
