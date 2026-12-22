//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock; the budget
// test measures wall time on purpose.

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	importsinbox "github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	importssubscribers "github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
)

// The team import (plan 2026-12-07 Task 4) through the real public chain (body limit, idempotency)
// and Postgres: POST /api/v1/users/bulk and GET /api/v1/users?import_id=.

// bulkClient is one caller's view of the bulk route: a token, the headers every call carries and
// the roles the rows name.
type bulkClient struct {
	f       e2eFixture
	token   string
	headers map[string]string
	roleID  string
	// leadRoleID is a role whose holders may manage others (a row named by manager_email needs it).
	leadRoleID string
}

func (c bulkClient) send(t *testing.T, importID uuid.UUID, dryRun bool, commandID string, rows ...command.ImportMemberRow) httpResp {
	t.Helper()
	h := map[string]string{"X-Command-Id": commandID}
	for k, v := range c.headers {
		h[k] = v
	}
	return c.f.doWithHeaders(t, http.MethodPost, "/api/v1/users/bulk", c.token, bulkimport.Request[command.ImportMemberRow]{
		DryRun: dryRun, ImportID: importID, FileName: "team.xlsx", LastChunk: true, Rows: rows,
	}, h)
}

func (c bulkClient) dry(t *testing.T, importID uuid.UUID, rows ...command.ImportMemberRow) httpResp {
	t.Helper()
	return c.send(t, importID, true, uuid.NewString(), rows...)
}

func (c bulkClient) commit(t *testing.T, importID uuid.UUID, rows ...command.ImportMemberRow) httpResp {
	t.Helper()
	return c.send(t, importID, false, uuid.NewString(), rows...)
}

func (c bulkClient) row(addr string) command.ImportMemberRow {
	return command.ImportMemberRow{FirstName: "Imported", LastName: "Member", Email: addr, RoleIDs: []string{c.roleID}}
}

// listed is GET /users with the query, as the owner (or the client's headers) reads it.
func (c bulkClient) listed(t *testing.T, query string) ports.ListUsersResponse {
	t.Helper()
	r := c.f.doWithHeaders(t, http.MethodGet, "/api/v1/users?"+query, c.token, nil, c.headers)
	c.f.wantStatus(t, "GET /users?"+query, r, http.StatusOK)
	return decodeInto[ports.ListUsersResponse](t, r.body)
}

// newBulkWorld is a fresh company behind the public chain, with its owner as the importing caller.
func newBulkWorld(t *testing.T, mutate func(*config.AppConfig), prefix string) (e2eFixture, bulkClient, registeredTenant) {
	t.Helper()
	fx, _ := newE2EChainFixture(t, mutate)
	owner := fx.registerAndLogin(t, prefix)
	c := bulkClient{f: fx, token: owner.AccessToken, headers: map[string]string{"X-Forwarded-For": "198.51.100.10"},
		roleID:     fx.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive),
		leadRoleID: fx.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead)}
	return fx, c, owner
}

func importedAddr(prefix string, i int) string {
	return fmt.Sprintf("%s-%d-%s@import.test", prefix, i, uuid.NewString()[:8])
}

func wantResults(t *testing.T, r httpResp, n int) []bulkimport.RowResult {
	t.Helper()
	out := decodeInto[struct {
		Results []bulkimport.RowResult `json:"results"`
	}](t, r.body)
	if len(out.Results) != n {
		t.Fatalf("results = %d, want %d: %s", len(out.Results), n, r.body)
	}
	return out.Results
}

func TestE2E_UsersBulk_DryRunThenCommit(t *testing.T) {
	t.Parallel()
	_, c, _ := newBulkWorld(t, nil, "bulkdry")
	importID := uuid.New()
	a, b := importedAddr("a", 1), importedAddr("b", 2)

	r := c.dry(t, importID, c.row(a), c.row(b))
	c.f.wantStatus(t, "dry run", r, http.StatusOK)
	for i, res := range wantResults(t, r, 2) {
		if !res.OK || res.ID != "" || res.Index != i {
			t.Fatalf("dry-run row %d = %+v, want ok, no id", i, res)
		}
	}
	if got := c.listed(t, "status=inactive&import_id="+importID.String()).Users; len(got) != 0 {
		t.Fatalf("a dry run wrote %d members", len(got))
	}

	r = c.commit(t, importID, c.row(a), c.row(b))
	c.f.wantStatus(t, "commit", r, http.StatusOK)
	results := wantResults(t, r, 2)
	got := c.listed(t, "status=inactive&import_id="+importID.String()).Users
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
	if n := len(c.listed(t, "status=all&import_id="+uuid.NewString()).Users); n != 0 {
		t.Errorf("another import lists %d members", n)
	}
	bad := c.f.doWithHeaders(t, http.MethodGet, "/api/v1/users?import_id=nope", c.token, nil, c.headers)
	c.f.wantStatus(t, "garbage import_id", bad, http.StatusBadRequest)
}

func TestE2E_UsersBulk_ReplayedCommandCreatesOnce(t *testing.T) {
	t.Parallel()
	_, c, _ := newBulkWorld(t, nil, "bulkreplay")
	importID, cmdID := uuid.New(), uuid.NewString()
	rows := []command.ImportMemberRow{c.row(importedAddr("r", 1)), c.row(importedAddr("r", 2))}

	first := c.send(t, importID, false, cmdID, rows...)
	c.f.wantStatus(t, "first", first, http.StatusOK)
	if first.header.Get("X-Idempotent-Replay") != "" {
		t.Fatal("the first answer is marked as a replay")
	}
	again := c.send(t, importID, false, cmdID, rows...)
	c.f.wantStatus(t, "retry", again, http.StatusOK)
	if again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("retry: replay=%q body %s, want the first answer replayed", again.header.Get("X-Idempotent-Replay"), again.body)
	}
	if n := c.listed(t, "status=inactive&import_id="+importID.String()).Users; len(n) != 2 {
		t.Fatalf("members after a replayed chunk = %d, want 2", len(n))
	}
}

func TestE2E_UsersBulk_RefusedChunkWritesNothing(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, nil, "bulkrefuse")
	member := f.createMember(t, owner, "already")
	importID := uuid.New()

	r := c.commit(t, importID, c.row(importedAddr("n", 1)), c.row(member.email), c.row(importedAddr("n", 3)))
	f.wantStatus(t, "refused chunk", r, http.StatusUnprocessableEntity)
	body := decodeInto[struct {
		Error   string                 `json:"error"`
		Results []bulkimport.RowResult `json:"results"`
	}](t, r.body)
	if body.Error != bulkimport.ErrCodeChunkRefused || len(body.Results) != 3 {
		t.Fatalf("422 body = %s", r.body)
	}
	if body.Results[1].OK || body.Results[1].Errors["email"][0] != command.ImportCodeAlreadyMember || !body.Results[0].OK || !body.Results[2].OK {
		t.Fatalf("verdicts = %+v", body.Results)
	}
	if n := len(c.listed(t, "status=all&import_id="+importID.String()).Users); n != 0 {
		t.Fatalf("a refused chunk wrote %d members", n)
	}
}

func TestE2E_UsersBulk_OperatorScope(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, nil, "bulkop")
	opPerson := uuid.NewString()
	p := permission.IdentityPermissions
	operator := mintOperatorJWTExact(t, f, opPerson, []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage}, false)
	op := bulkClient{f: f, token: operator, roleID: c.roleID,
		headers: map[string]string{"X-Forwarded-For": "198.51.100.11", "X-Tenant-Id": owner.TenantID}}
	importID := uuid.New()
	boss, rep := importedAddr("boss", 1), importedAddr("rep", 2)
	repRow := op.row(rep)
	repRow.ManagerEmail = boss
	bossRow := op.row(boss)
	bossRow.RoleIDs = []string{c.leadRoleID}

	// without the reason: refused before anything is judged
	noReason := map[string]string{"X-Forwarded-For": "198.51.100.11", "X-Tenant-Id": owner.TenantID, "X-Tenant-Scope-Reason": ""}
	r := bulkClient{f: f, token: operator, roleID: c.roleID, headers: noReason}.commit(t, importID, bossRow, repRow)
	f.wantForbidden(t, "no reason", r, http.StatusBadRequest, "tenant_scope_reason_required")

	r = op.commit(t, importID, bossRow, repRow)
	f.wantStatus(t, "operator commit", r, http.StatusOK)
	wantResults(t, r, 2)
	if n := len(c.listed(t, "status=inactive&import_id="+importID.String()).Users); n != 2 {
		t.Fatalf("the operator's import created %d members, want 2", n)
	}
	// the reporting-line row is the operator's (support), attributed to no member of the company
	var reportID string
	for _, u := range c.listed(t, "status=inactive&import_id="+importID.String()).Users {
		if u.Email == rep {
			reportID = u.MembershipID
		}
	}
	h := f.authedJSON(t, http.MethodGet, "/api/v1/users/"+reportID+"/reporting-history", owner.AccessToken, nil)
	f.wantStatus(t, "reporting history", h, http.StatusOK)
	changes := decodeInto[ports.ListReportingHistoryResponse](t, h.body).Changes
	if len(changes) != 1 || !changes[0].BySupport || changes[0].ChangedBy != "" || changes[0].BatchID == "" {
		t.Fatalf("history = %+v, want one change by support, no member, with a batch", changes)
	}
}

func TestE2E_UsersBulk_BelowAdminTier(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, nil, "bulktier")
	mgr := f.createMember(t, owner, "salesmgr")
	f.assignRole(t, owner.AccessToken, mgr.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesManager))
	tok := f.loginToken(t, mgr.email, mgr.password)
	low := bulkClient{f: f, token: tok, roleID: c.roleID, headers: map[string]string{"X-Forwarded-For": "198.51.100.12"}}
	r := low.dry(t, uuid.New(), low.row(importedAddr("x", 1)))
	if r.status != http.StatusForbidden {
		t.Errorf("sales manager: %d %s, want 403", r.status, r.body)
	}
}

func TestE2E_UsersBulk_BudgetPerCompany(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, func(cfg *config.AppConfig) { cfg.RateLimit.BulkImport = config.RouteLimit{PerMinute: 1, Burst: 2} }, "bulkbudget")
	otherOwner := f.registerAndLogin(t, "bulkbudgetb")
	other := bulkClient{f: f, token: otherOwner.AccessToken, headers: c.headers, roleID: f.roleIDByName(t, otherOwner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)}
	// a second admin of the SAME company: the budget is the company's, not the member's
	adm := f.createMember(t, owner, "bulkbudgetadmin")
	f.assignRole(t, owner.AccessToken, adm.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.Administrator))
	admin := bulkClient{f: f, token: f.loginToken(t, adm.email, adm.password), headers: c.headers, roleID: c.roleID}

	for i := range 2 {
		f.wantStatus(t, fmt.Sprintf("chunk %d", i+1), c.dry(t, uuid.New(), c.row(importedAddr("b", i))), http.StatusOK)
	}
	for who, caller := range map[string]bulkClient{"third chunk": c, "the second admin's first chunk": admin} {
		r := caller.dry(t, uuid.New(), caller.row(importedAddr("b", 3)))
		f.wantStatus(t, who, r, http.StatusTooManyRequests)
		if e := decodeError(t, r.body); e.Error != bulkimport.ErrCodeRateLimited || r.header.Get("Retry-After") == "" {
			t.Fatalf("%s: 429 = %s, Retry-After %q", who, r.body, r.header.Get("Retry-After"))
		}
	}
	f.wantStatus(t, "another company", other.dry(t, uuid.New(), other.row(importedAddr("b", 4))), http.StatusOK)
}

func TestE2E_UsersBulk_PersonInAnotherCompany(t *testing.T) {
	t.Parallel()
	f, c, _ := newBulkWorld(t, nil, "bulkelsewherea")
	ownerB := f.registerAndLogin(t, "bulkelsewhereb")
	inB := f.createMember(t, ownerB, "elsewhere")
	importID := uuid.New()

	// neither run says the person exists elsewhere (it would let a file probe who is someone's
	// sign-in; ADR 0079 amendment: the imported membership gets a login of its own at activation)
	r := c.dry(t, importID, c.row(inB.email))
	f.wantStatus(t, "dry run", r, http.StatusOK)
	if res := wantResults(t, r, 1)[0]; !res.OK || len(res.Warnings) != 0 {
		t.Fatalf("dry run = %+v, want ok and no warning", res)
	}
	r = c.commit(t, importID, c.row(inB.email))
	f.wantStatus(t, "commit", r, http.StatusOK)
	res := wantResults(t, r, 1)[0]
	if !res.OK || len(res.Warnings) != 0 {
		t.Fatalf("commit = %+v, want ok and no warning", res)
	}
	// one person row: the new membership belongs to the person B already knows (emails are unique)
	imported := c.listed(t, "status=inactive&import_id="+importID.String()).Users
	if len(imported) != 1 || imported[0].PersonID != inB.personID {
		t.Fatalf("imported members = %+v, want one of person %s", imported, inB.personID)
	}
	// B's own password still signs in to B, and to B alone: the imported membership has no login yet
	if tok := f.loginToken(t, inB.email, inB.password); tenantOfToken(t, tok) != ownerB.TenantID {
		t.Fatalf("B's password signed in to %s, want B %s", tenantOfToken(t, tok), ownerB.TenantID)
	}
}

// The controller's ruling on the budget: a full chunk of 500 valid rows (250 of them reporting to
// one of 5 managers of the same chunk) must answer in under 3 s, dry run and commit alike (the BFF's
// upstream timeout is 10 s); and so must a 500-row dry run whose every row is already a member.
const bulkBudget = 3 * time.Second

func TestE2E_UsersBulk_FullChunkFitsTheBudget(t *testing.T) {
	t.Parallel()
	f, c, _ := newBulkWorld(t, nil, "bulkfull")
	importID := uuid.New()
	rows := make([]command.ImportMemberRow, 500)
	for i := range rows {
		rows[i] = c.row(importedAddr("full", i))
		if i < 5 {
			rows[i].RoleIDs = []string{c.leadRoleID}
		}
		if i >= 5 && i%2 == 1 {
			rows[i].ManagerEmail = rows[i%5].Email // 250 rows under the 5 managers of rows 0 to 4
		}
	}
	timed := func(what string, dry bool) {
		t.Helper()
		start := time.Now()
		r := c.send(t, importID, dry, uuid.NewString(), rows...)
		took := time.Since(start)
		t.Logf("BUDGET %s: %v", what, took)
		f.wantStatus(t, what, r, http.StatusOK)
		for i, res := range wantResults(t, r, 500) {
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
	if n := c.listed(t, "status=inactive").StatusCounts.Inactive; n != 500 {
		t.Fatalf("inactive members = %d, want 500", n)
	}
	// the same 500 again: every row is already a member, still one bounded chunk
	start := time.Now()
	r := c.send(t, uuid.New(), true, uuid.NewString(), rows...)
	took := time.Since(start)
	t.Logf("BUDGET 500 rows dry run, every row already a member: %v", took)
	f.wantStatus(t, "all-existing dry run", r, http.StatusOK)
	for i, res := range wantResults(t, r, 500) {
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
func TestE2E_UsersBulk_CommitWithoutCommandIDIsRefused(t *testing.T) {
	t.Parallel()
	f, c, _ := newBulkWorld(t, nil, "bulknocmd")
	importID := uuid.New()
	rows := []command.ImportMemberRow{c.row(importedAddr("nc", 1))}

	r := c.send(t, importID, false, "", rows...)
	f.wantStatus(t, "commit without X-Command-Id", r, http.StatusBadRequest)
	if e := decodeError(t, r.body); e.Error != bulkimport.ErrCodeCommandIDRequired || len(e.Errors["X-Command-Id"]) != 1 || e.Errors["X-Command-Id"][0] != "required" {
		t.Fatalf("400 = %s, want command_id_required naming X-Command-Id", r.body)
	}
	if n := len(c.listed(t, "status=all&import_id="+importID.String()).Users); n != 0 {
		t.Fatalf("a commit without a command id wrote %d members", n)
	}
	f.wantStatus(t, "dry run without X-Command-Id", c.send(t, importID, true, "", rows...), http.StatusOK)
}

// A body over the chain's 1 MiB limit answers the bulk contract's 413 import_chunk_too_large,
// whether or not it carries X-Command-Id (the BFF always sends one): the idempotency middleware
// leaves an oversized body to the route (review T4 minor 1).
func TestE2E_UsersBulk_OversizedChunkIs413WithOrWithoutCommandID(t *testing.T) {
	t.Parallel()
	f, c, _ := newBulkWorld(t, nil, "bulkhuge")
	row := c.row(importedAddr("huge", 1))
	row.FirstName = strings.Repeat("a", 1<<20+1)
	for _, cmdID := range []string{uuid.NewString(), ""} {
		r := c.send(t, uuid.New(), false, cmdID, row)
		f.wantStatus(t, "oversized chunk (command id "+cmdID+")", r, http.StatusRequestEntityTooLarge)
		if e := decodeError(t, r.body); e.Error != bulkimport.ErrCodeTooLarge {
			t.Fatalf("413 = %s, want %s", r.body, bulkimport.ErrCodeTooLarge)
		}
	}
}

// runImportLog starts the forwarder and a router hosting the import log's subscribers (every kind's:
// the team import, suppliers, the catalogue, customers and open bills), bound as cmd/worker binds
// them, and answers the log's repository for reading the lines. `also` are further subscribers for the same
// router (one forwarder drains the outbox, so a test that needs others passes them here).
func runImportLog(t *testing.T, f e2eFixture, also ...cqrs.EventHandler) *importsadapters.ImportLogRepository {
	t.Helper()
	return runImportLogOver(t, f, nil, nil, also...)
}

// runImportLogOver is runImportLog with the inbox the log's apply writes wrapped by wrapInbox (nil: as it
// is), so a test can fail the apply where a crash would; and the log's own writes (the apply, the chunk
// ledger, the log) on applyPool (nil: f.Pool) while the router and the forwarder keep f.Pool.
func runImportLogOver(t *testing.T, f e2eFixture, wrapInbox func(importsinbox.Repository) importsinbox.Repository, applyPool *pgxpool.Pool, also ...cqrs.EventHandler) *importsadapters.ImportLogRepository {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	ap, atx := f.Pool, tx
	if applyPool != nil {
		ap, atx = applyPool, pg.NewTransactor(applyPool)
	}
	log := silentLogger()
	repo := importsadapters.NewImportLogRepository(ap, atx)
	var rows importsinbox.Repository = importsadapters.NewInboxRepository(ap, atx)
	if wrapInbox != nil {
		rows = wrapInbox(rows)
	}
	apply := importscommand.NewApplyChunkHandler(repo.Chunks(), importsadapters.NewClaimedKeys(ap, atx), rows,
		importsadapters.NewOutboxEnqueuer(), time.Now, log)
	ingest := importssubscribers.NewChunkIngest(atx, apply, importscommand.NewRecordChunkHandler(repo.Chunks(), repo))
	sub := importssubscribers.NewIdentityChunksSubscriber(ingest)
	suppliers := importssubscribers.NewPurchaseChunksSubscriber(ingest)
	catalog := importssubscribers.NewInventoryChunksSubscriber(ingest)
	customers := importssubscribers.NewOrdersChunksSubscriber(ingest)
	crm := importssubscribers.NewCRMChunksSubscriber(ingest)
	stack := policyStack{pool: f.Pool, tx: tx, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.pubsub.Close() })
	stack.runRouter(t, slices.Concat(importssubscribers.Handlers(sub), importssubscribers.PurchaseHandlers(suppliers),
		importssubscribers.InventoryHandlers(catalog), importssubscribers.OrdersHandlers(customers), importssubscribers.CRMHandlers(crm), also))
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
	return repo
}

// The import log through the whole path (command -> outbox -> forwarder -> router -> subscriber ->
// log): a committed chunk retried under its X-Command-Id is replayed and counted once; a refused
// chunk retried under its X-Command-Id is refused again, emits a second refusal naming the same
// chunk, and its failed row is counted once. The forwarder publishes one message at a time, so
// once the last chunk's line shows, both refusals were handled.
func TestE2E_UsersBulk_ARetriedChunkCountsOnceInTheLog(t *testing.T) {
	t.Parallel()
	f, c, owner := newBulkWorld(t, nil, "bulklog")
	log := runImportLog(t, f)
	importID := uuid.New()
	committed, refused := uuid.NewString(), uuid.NewString()
	rows := []command.ImportMemberRow{c.row(importedAddr("lg", 1)), c.row(importedAddr("lg", 2))}
	bad := []command.ImportMemberRow{c.row(importedAddr("lg", 3)), c.row("not-an-email@")}

	f.wantStatus(t, "commit", c.send(t, importID, false, committed, rows...), http.StatusOK)
	if r := c.send(t, importID, false, committed, rows...); r.status != http.StatusOK || r.header.Get("X-Idempotent-Replay") != "true" {
		t.Fatalf("retried commit: %d replay=%q, want the 200 replayed", r.status, r.header.Get("X-Idempotent-Replay"))
	}
	for i := range 2 {
		f.wantStatus(t, fmt.Sprintf("refused chunk, attempt %d", i+1), c.send(t, importID, false, refused, bad...), http.StatusUnprocessableEntity)
	}
	f.wantStatus(t, "last chunk", c.send(t, importID, false, uuid.NewString(), c.row(importedAddr("lg", 4))), http.StatusOK)

	var line *importlog.Entry
	waitFor(t, "the last chunk is on the line", func() bool {
		e, err := log.GetByID(t.Context(), tenant.ID(owner.TenantID), importlog.ID(importID.String()))
		line = e
		return err == nil && e.Created() == 3
	})
	if line.Failed() != 1 || line.Status() != importlog.StatusDone {
		t.Fatalf("line created %d failed %d status %s, want 3, 1 (the retried refusal once), done", line.Created(), line.Failed(), line.Status())
	}
}
