//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock; the budget
// test measures wall time on purpose.

package ports_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// The team import (plan 2026-12-07 Task 4) through the real public chain (body limit, idempotency)
// and Postgres: POST /api/v1/users/bulk and GET /api/v1/users?import_id=.

// newBulkWorld is a fresh company behind the public chain, with its owner as the importing caller.
func newBulkWorld(t *testing.T, mutate func(*config.AppConfig), prefix string) (hosttest.HTTPFixture, hosttest.BulkClient, hosttest.RegisteredTenant) {
	t.Helper()
	fx, _ := hosttest.NewHTTPChainFixture(t, mutate)
	owner := fx.RegisterAndLogin(t, prefix)
	c := hosttest.BulkClient{F: fx, Token: owner.AccessToken, Headers: map[string]string{"X-Forwarded-For": "198.51.100.10"},
		RoleID:     fx.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive),
		LeadRoleID: fx.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead)}
	return fx, c, owner
}

func importedAddr(prefix string, i int) string {
	return fmt.Sprintf("%s-%d-%s@import.test", prefix, i, uuid.NewString()[:8])
}

func TestHTTP_UsersBulk_DryRunThenCommit(t *testing.T) {
	t.Parallel()
	_, c, _ := newBulkWorld(t, nil, "bulkdry")
	importID := uuid.New()
	a, b := importedAddr("a", 1), importedAddr("b", 2)

	r := c.Dry(t, importID, c.Row(a), c.Row(b))
	c.F.WantStatus(t, "dry run", r, http.StatusOK)
	for i, res := range hosttest.WantResults(t, r, 2) {
		if !res.OK || res.ID != "" || res.Index != i {
			t.Fatalf("dry-run row %d = %+v, want ok, no id", i, res)
		}
	}
	if got := c.Listed(t, "status=inactive&import_id="+importID.String()).Users; len(got) != 0 {
		t.Fatalf("a dry run wrote %d members", len(got))
	}

	r = c.Commit(t, importID, c.Row(a), c.Row(b))
	c.F.WantStatus(t, "commit", r, http.StatusOK)
	results := hosttest.WantResults(t, r, 2)
	got := c.Listed(t, "status=inactive&import_id="+importID.String()).Users
	if len(got) != 2 {
		t.Fatalf("imported members = %d, want 2", len(got))
	}
	ids := map[string]string{}
	for _, u := range got {
		if u.Status != "inactive" {
			t.Errorf("%s status %q, want inactive", u.Email, u.Status)
		}
		ids[u.MembershipID] = u.Email
	}
	for _, res := range results {
		if !res.OK || ids[res.ID] == "" {
			t.Errorf("result %+v: its id is not among the imported members %v", res, ids)
		}
	}
	// an unrelated import id lists nobody; garbage is a 400
	if n := len(c.Listed(t, "status=all&import_id="+uuid.NewString()).Users); n != 0 {
		t.Errorf("another import lists %d members", n)
	}
	bad := c.F.DoWithHeaders(t, http.MethodGet, "/api/v1/users?import_id=nope", c.Token, nil, c.Headers)
	c.F.WantStatus(t, "garbage import_id", bad, http.StatusBadRequest)
}

func TestHTTP_UsersBulk_ReplayedCommandCreatesOnce(t *testing.T) {
	t.Parallel()
	_, c, _ := newBulkWorld(t, nil, "bulkreplay")
	importID, cmdID := uuid.New(), uuid.NewString()
	rows := []command.ImportMemberRow{c.Row(importedAddr("r", 1)), c.Row(importedAddr("r", 2))}

	first := c.Send(t, importID, false, cmdID, rows...)
	c.F.WantStatus(t, "first", first, http.StatusOK)
	if first.Header.Get("X-Idempotent-Replay") != "" {
		t.Fatal("the first answer is marked as a replay")
	}
	again := c.Send(t, importID, false, cmdID, rows...)
	c.F.WantStatus(t, "retry", again, http.StatusOK)
	if again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("retry: replay=%q body %s, want the first answer replayed", again.Header.Get("X-Idempotent-Replay"), again.Body)
	}
	if n := c.Listed(t, "status=inactive&import_id="+importID.String()).Users; len(n) != 2 {
		t.Fatalf("members after a replayed chunk = %d, want 2", len(n))
	}
}

func TestHTTP_UsersBulk_RefusedChunkWritesNothing(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, nil, "bulkrefuse")
	member := f.CreateMember(t, owner, "already")
	importID := uuid.New()

	r := c.Commit(t, importID, c.Row(importedAddr("n", 1)), c.Row(member.Email), c.Row(importedAddr("n", 3)))
	f.WantStatus(t, "refused chunk", r, http.StatusUnprocessableEntity)
	body := hosttest.DecodeInto[struct {
		Error   string                 `json:"error"`
		Results []bulkimport.RowResult `json:"results"`
	}](t, r.Body)
	if body.Error != bulkimport.ErrCodeChunkRefused || len(body.Results) != 3 {
		t.Fatalf("422 body = %s", r.Body)
	}
	if body.Results[1].OK || body.Results[1].Errors["email"][0] != command.ImportCodeAlreadyMember || !body.Results[0].OK || !body.Results[2].OK {
		t.Fatalf("verdicts = %+v", body.Results)
	}
	if n := len(c.Listed(t, "status=all&import_id="+importID.String()).Users); n != 0 {
		t.Fatalf("a refused chunk wrote %d members", n)
	}
}

func TestHTTP_UsersBulk_OperatorScope(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, nil, "bulkop")
	opPerson := uuid.NewString()
	p := permission.IdentityPermissions
	operator := hosttest.MintOperatorJWTExact(t, f, opPerson, []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage}, false)
	op := hosttest.BulkClient{F: f, Token: operator, RoleID: c.RoleID,
		Headers: map[string]string{"X-Forwarded-For": "198.51.100.11", "X-Tenant-Id": owner.TenantID}}
	importID := uuid.New()
	boss, rep := importedAddr("boss", 1), importedAddr("rep", 2)
	repRow := op.Row(rep)
	repRow.ManagerEmail = boss
	bossRow := op.Row(boss)
	bossRow.RoleIDs = []string{c.LeadRoleID}

	// without the reason: refused before anything is judged
	noReason := map[string]string{"X-Forwarded-For": "198.51.100.11", "X-Tenant-Id": owner.TenantID, "X-Tenant-Scope-Reason": ""}
	r := hosttest.BulkClient{F: f, Token: operator, RoleID: c.RoleID, Headers: noReason}.Commit(t, importID, bossRow, repRow)
	f.WantForbidden(t, "no reason", r, http.StatusBadRequest, "tenant_scope_reason_required")

	r = op.Commit(t, importID, bossRow, repRow)
	f.WantStatus(t, "operator commit", r, http.StatusOK)
	hosttest.WantResults(t, r, 2)
	if n := len(c.Listed(t, "status=inactive&import_id="+importID.String()).Users); n != 2 {
		t.Fatalf("the operator's import created %d members, want 2", n)
	}
	// the reporting-line row is the operator's (support), attributed to no member of the company
	var reportID string
	for _, u := range c.Listed(t, "status=inactive&import_id="+importID.String()).Users {
		if u.Email == rep {
			reportID = u.MembershipID
		}
	}
	h := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+reportID+"/reporting-history", owner.AccessToken, nil)
	f.WantStatus(t, "reporting history", h, http.StatusOK)
	changes := hosttest.DecodeInto[ports.ListReportingHistoryResponse](t, h.Body).Changes
	if len(changes) != 1 || !changes[0].BySupport || changes[0].ChangedBy != "" || changes[0].BatchID == "" {
		t.Fatalf("history = %+v, want one change by support, no member, with a batch", changes)
	}
}

func TestHTTP_UsersBulk_BelowAdminTier(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, nil, "bulktier")
	mgr := f.CreateMember(t, owner, "salesmgr")
	f.AssignRole(t, owner.AccessToken, mgr.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesManager))
	tok := f.LoginToken(t, mgr.Email, mgr.Password)
	low := hosttest.BulkClient{F: f, Token: tok, RoleID: c.RoleID, Headers: map[string]string{"X-Forwarded-For": "198.51.100.12"}}
	r := low.Dry(t, uuid.New(), low.Row(importedAddr("x", 1)))
	if r.Status != http.StatusForbidden {
		t.Errorf("sales manager: %d %s, want 403", r.Status, r.Body)
	}
}

func TestHTTP_UsersBulk_BudgetPerCompany(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, func(cfg *config.AppConfig) { cfg.RateLimit.BulkImport = config.RouteLimit{PerMinute: 1, Burst: 2} }, "bulkbudget")
	otherOwner := f.RegisterAndLogin(t, "bulkbudgetb")
	other := hosttest.BulkClient{F: f, Token: otherOwner.AccessToken, Headers: c.Headers, RoleID: f.RoleIDByName(t, otherOwner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)}
	// a second admin of the SAME company: the budget is the company's, not the member's
	adm := f.CreateMember(t, owner, "bulkbudgetadmin")
	f.AssignRole(t, owner.AccessToken, adm.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.Administrator))
	admin := hosttest.BulkClient{F: f, Token: f.LoginToken(t, adm.Email, adm.Password), Headers: c.Headers, RoleID: c.RoleID}

	for i := range 2 {
		f.WantStatus(t, fmt.Sprintf("chunk %d", i+1), c.Dry(t, uuid.New(), c.Row(importedAddr("b", i))), http.StatusOK)
	}
	for who, caller := range map[string]hosttest.BulkClient{"third chunk": c, "the second admin's first chunk": admin} {
		r := caller.Dry(t, uuid.New(), caller.Row(importedAddr("b", 3)))
		f.WantStatus(t, who, r, http.StatusTooManyRequests)
		if e := hosttest.DecodeError(t, r.Body); e.Error != bulkimport.ErrCodeRateLimited || r.Header.Get("Retry-After") == "" {
			t.Fatalf("%s: 429 = %s, Retry-After %q", who, r.Body, r.Header.Get("Retry-After"))
		}
	}
	f.WantStatus(t, "another company", other.Dry(t, uuid.New(), other.Row(importedAddr("b", 4))), http.StatusOK)
}

func TestHTTP_UsersBulk_PersonInAnotherCompany(t *testing.T) {
	t.Parallel()
	f, c, _ := newBulkWorld(t, nil, "bulkelsewherea")
	ownerB := f.RegisterAndLogin(t, "bulkelsewhereb")
	inB := f.CreateMember(t, ownerB, "elsewhere")
	importID := uuid.New()

	// neither run says the person exists elsewhere (it would let a file probe who is someone's
	// sign-in; ADR 0079 amendment: the imported membership gets a login of its own at activation)
	r := c.Dry(t, importID, c.Row(inB.Email))
	f.WantStatus(t, "dry run", r, http.StatusOK)
	if res := hosttest.WantResults(t, r, 1)[0]; !res.OK || len(res.Warnings) != 0 {
		t.Fatalf("dry run = %+v, want ok and no warning", res)
	}
	r = c.Commit(t, importID, c.Row(inB.Email))
	f.WantStatus(t, "commit", r, http.StatusOK)
	res := hosttest.WantResults(t, r, 1)[0]
	if !res.OK || len(res.Warnings) != 0 {
		t.Fatalf("commit = %+v, want ok and no warning", res)
	}
	// one person row: the new membership belongs to the person B already knows (emails are unique)
	imported := c.Listed(t, "status=inactive&import_id="+importID.String()).Users
	if len(imported) != 1 || imported[0].PersonID != inB.PersonID {
		t.Fatalf("imported members = %+v, want one of person %s", imported, inB.PersonID)
	}
	// B's own password still signs in to B, and to B alone: the imported membership has no login yet
	if tok := f.LoginToken(t, inB.Email, inB.Password); hosttest.TenantOfToken(t, tok) != ownerB.TenantID {
		t.Fatalf("B's password signed in to %s, want B %s", hosttest.TenantOfToken(t, tok), ownerB.TenantID)
	}
}

// The controller's ruling on the budget: a full chunk of 500 valid rows (250 of them reporting to
// one of 5 managers of the same chunk) must answer in under 3 s, dry run and commit alike (the BFF's
// upstream timeout is 10 s); and so must a 500-row dry run whose every row is already a member.
const bulkBudget = 3 * time.Second

func TestHTTP_UsersBulk_FullChunkFitsTheBudget(t *testing.T) {
	t.Parallel()
	f, c, _ := newBulkWorld(t, nil, "bulkfull")
	importID := uuid.New()
	rows := make([]command.ImportMemberRow, 500)
	for i := range rows {
		rows[i] = c.Row(importedAddr("full", i))
		if i < 5 {
			rows[i].RoleIDs = []string{c.LeadRoleID}
		}
		if i >= 5 && i%2 == 1 {
			rows[i].ManagerEmail = rows[i%5].Email // 250 rows under the 5 managers of rows 0 to 4
		}
	}
	timed := func(what string, dry bool) {
		t.Helper()
		start := time.Now()
		r := c.Send(t, importID, dry, uuid.NewString(), rows...)
		took := time.Since(start)
		t.Logf("BUDGET %s: %v", what, took)
		f.WantStatus(t, what, r, http.StatusOK)
		for i, res := range hosttest.WantResults(t, r, 500) {
			if !res.OK {
				t.Fatalf("%s row %d: %+v", what, i, res)
			}
		}
		if took >= bulkBudget {
			t.Errorf("%s took %v, want under %v", what, took, bulkBudget)
		}
	}
	timed("500 rows dry run", true)
	timed("500 rows commit", false)
	if n := c.Listed(t, "status=inactive").StatusCounts.Inactive; n != 500 {
		t.Fatalf("inactive members = %d, want 500", n)
	}
	// the same 500 again: every row is already a member, still one bounded chunk
	start := time.Now()
	r := c.Send(t, uuid.New(), true, uuid.NewString(), rows...)
	took := time.Since(start)
	t.Logf("BUDGET 500 rows dry run, every row already a member: %v", took)
	f.WantStatus(t, "all-existing dry run", r, http.StatusOK)
	for i, res := range hosttest.WantResults(t, r, 500) {
		if res.OK || res.Errors["email"][0] != command.ImportCodeAlreadyMember {
			t.Fatalf("row %d = %+v, want already_member", i, res)
		}
	}
	if took >= bulkBudget {
		t.Errorf("all-existing dry run took %v, want under %v", took, bulkBudget)
	}
}

// A commit is a command (ruling on review I2): without X-Command-Id it is 400
// command_id_required naming the header, and nothing is written; a dry run needs none.
func TestHTTP_UsersBulk_CommitWithoutCommandIDIsRefused(t *testing.T) {
	t.Parallel()
	f, c, _ := newBulkWorld(t, nil, "bulknocmd")
	importID := uuid.New()
	rows := []command.ImportMemberRow{c.Row(importedAddr("nc", 1))}

	r := c.Send(t, importID, false, "", rows...)
	f.WantStatus(t, "commit without X-Command-Id", r, http.StatusBadRequest)
	if e := hosttest.DecodeError(t, r.Body); e.Error != bulkimport.ErrCodeCommandIDRequired || len(e.Errors["X-Command-Id"]) != 1 || e.Errors["X-Command-Id"][0] != "required" {
		t.Fatalf("400 = %s, want command_id_required naming X-Command-Id", r.Body)
	}
	if n := len(c.Listed(t, "status=all&import_id="+importID.String()).Users); n != 0 {
		t.Fatalf("a commit without a command id wrote %d members", n)
	}
	f.WantStatus(t, "dry run without X-Command-Id", c.Send(t, importID, true, "", rows...), http.StatusOK)
}

// A body over the chain's 1 MiB limit answers the bulk contract's 413 import_chunk_too_large,
// whether or not it carries X-Command-Id (the BFF always sends one): the idempotency middleware
// leaves an oversized body to the route (review T4 minor 1).
func TestHTTP_UsersBulk_OversizedChunkIs413WithOrWithoutCommandID(t *testing.T) {
	t.Parallel()
	f, c, _ := newBulkWorld(t, nil, "bulkhuge")
	row := c.Row(importedAddr("huge", 1))
	row.FirstName = strings.Repeat("a", 1<<20+1)
	for _, cmdID := range []string{uuid.NewString(), ""} {
		r := c.Send(t, uuid.New(), false, cmdID, row)
		f.WantStatus(t, "oversized chunk (command id "+cmdID+")", r, http.StatusRequestEntityTooLarge)
		if e := hosttest.DecodeError(t, r.Body); e.Error != bulkimport.ErrCodeTooLarge {
			t.Fatalf("413 = %s, want %s", r.Body, bulkimport.ErrCodeTooLarge)
		}
	}
}

// The import log through the whole path (command -> outbox -> forwarder -> router -> subscriber ->
// log): a committed chunk retried under its X-Command-Id is replayed and counted once; a refused
// chunk retried under its X-Command-Id is refused again, emits a second refusal naming the same
// chunk, and its failed row is counted once. The forwarder publishes one message at a time, so
// once the last chunk's line shows, both refusals were handled.
func TestHTTP_UsersBulk_ARetriedChunkCountsOnceInTheLog(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, nil, "bulklog")
	log := hosttest.RunImportLog(t, f)
	importID := uuid.New()
	committed, refused := uuid.NewString(), uuid.NewString()
	rows := []command.ImportMemberRow{c.Row(importedAddr("lg", 1)), c.Row(importedAddr("lg", 2))}
	bad := []command.ImportMemberRow{c.Row(importedAddr("lg", 3)), c.Row("not-an-email@")}

	f.WantStatus(t, "commit", c.Send(t, importID, false, committed, rows...), http.StatusOK)
	if r := c.Send(t, importID, false, committed, rows...); r.Status != http.StatusOK || r.Header.Get("X-Idempotent-Replay") != "true" {
		t.Fatalf("retried commit: %d replay=%q, want the 200 replayed", r.Status, r.Header.Get("X-Idempotent-Replay"))
	}
	for i := range 2 {
		f.WantStatus(t, fmt.Sprintf("refused chunk, attempt %d", i+1), c.Send(t, importID, false, refused, bad...), http.StatusUnprocessableEntity)
	}
	f.WantStatus(t, "last chunk", c.Send(t, importID, false, uuid.NewString(), c.Row(importedAddr("lg", 4))), http.StatusOK)

	var line *importlog.Entry
	hosttest.WaitFor(t, "the last chunk is on the line", func() bool {
		e, err := log.GetByID(t.Context(), tenancy.ID(owner.TenantID), importlog.ID(importID.String()))
		line = e
		return err == nil && e.Created() == 3
	})
	if line.Failed() != 1 || line.Status() != importlog.StatusDone {
		t.Fatalf("line created %d failed %d status %s, want 3, 1 (the retried refusal once), done", line.Created(), line.Failed(), line.Status())
	}
}
