//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
//
// arch-test:raw-sql-justified — the proofs count rows of three modules (CRM leads, Tasks work items,
// the imports ledger and inbox, Orders account history) as the database owner, and install a failing
// trigger on orders.customer_accounts: a real failure of the account insert, to prove the lead and
// its account share one transaction.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The workbook's Customers sheet (workbook importer Task 8) through the real public chain and Postgres:
// POST /api/v1/orders/customer-accounts/bulk lands CRM leads and their Orders accounts.

const customersBulkPath = "/api/v1/orders/customer-accounts/bulk"

type customersWorld struct {
	f       e2eFixture
	owner   registeredTenant
	headers map[string]string
	orders  ordersapp.Application
}

func newCustomersWorld(t *testing.T, prefix string) *customersWorld {
	t.Helper()
	var orders ordersapp.Application
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, w identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		crm := buildCrmApp(pool, time.Now).App
		imports := buildImportsApp(pool, time.Now)
		orders = buildOrdersApp(pool, nil, importDeps{Ledger: importLedger(imports), Budget: w.BulkImport})
		return crm, orders, []serverOption{withImports(imports)}
	})
	return &customersWorld{f: f, owner: f.registerAndLogin(t, prefix), orders: orders,
		headers: map[string]string{"X-Forwarded-For": "198.51.100.18"}}
}

func (w *customersWorld) send(t *testing.T, token string, dryRun bool, importID uuid.UUID, rows ...orderscommand.ImportCustomerRow) httpResp {
	t.Helper()
	h := map[string]string{"X-Command-Id": uuid.NewString()}
	for k, v := range w.headers {
		h[k] = v
	}
	return w.f.doWithHeaders(t, http.MethodPost, customersBulkPath, token, bulkimport.LandingRequest[orderscommand.ImportCustomerRow]{
		DryRun: dryRun, ImportID: importID, FileName: "customers.xlsx", LastChunk: true, Rows: rows,
	}, h)
}

type landedAnswer struct {
	ImportID uuid.UUID           `json:"import_id"`
	Results  []bulkimport.Landed `json:"results"`
}

func (w *customersWorld) commit(t *testing.T, importID uuid.UUID, rows ...orderscommand.ImportCustomerRow) landedAnswer {
	t.Helper()
	r := w.send(t, w.owner.AccessToken, false, importID, rows...)
	w.f.wantStatus(t, "commit", r, http.StatusOK)
	return decodeInto[landedAnswer](t, r.body)
}

func (w *customersWorld) lead(t *testing.T, id string) crmports.LeadDto {
	t.Helper()
	r := w.f.doWithHeaders(t, http.MethodGet, "/api/v1/crm/leads/"+id, w.owner.AccessToken, nil, w.headers)
	w.f.wantStatus(t, "GET lead", r, http.StatusOK)
	return decodeInto[crmports.LeadDto](t, r.body)
}

// ownerCount runs a count as the database owner (no row-level security in the way).
func ownerCount(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	ownerDo(t, pool, func(conn *pgx.Conn) error { return conn.QueryRow(t.Context(), sql, args...).Scan(&n) })
	return n
}

func ownerDo(t *testing.T, pool *pgxpool.Pool, fn func(*pgx.Conn) error) {
	t.Helper()
	dsn, ok := ownerDSNs.Load(pool)
	if !ok {
		t.Fatal("no owner connection recorded for this fixture")
	}
	conn, err := pgx.Connect(t.Context(), dsn.(string))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if err := fn(conn); err != nil {
		t.Fatalf("owner statement: %v", err)
	}
}

func states(res landedAnswer) []bulkimport.State {
	out := make([]bulkimport.State, len(res.Results))
	for i, r := range res.Results {
		out[i] = r.State
	}
	return out
}

func eventTypes(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, e := range messagingtest.EventTypes(messagingtest.DrainOutbox(t.Context(), t, pool)) {
		out[e]++
	}
	return out
}

// After a commit the customers read as converted leads of source imported (the one without a phone
// incomplete, its phone gap blocking calls), the one with credit terms has its account, the tasks
// module holds no task for any of them and no crm.lead_converted.v1 is in the outbox: an imported
// customer is not a sale to chase.
func TestE2E_CustomerAccountsBulk_NoNinetyDayTask(t *testing.T) {
	w := newCustomersWorld(t, "custbulk")
	rows := []orderscommand.ImportCustomerRow{
		{Key: "C1", Name: "Sharma Medicals", Phone: "98290 12345", Pincode: "302001", AddressLine1: "12 MI Road",
			GSTIN: "08ABCDE1234F1Z5", State: "Maharashtra", CreditLimit: "50000", TermsDays: "30", PAN: "ABCPE1234F"},
		{Key: "C2", Name: "Gupta Pharma", Pincode: "302002", AddressLine1: "5 Station Road", State: "Rajasthan"},
	}

	dry := w.send(t, w.owner.AccessToken, true, uuid.Nil, rows...)
	w.f.wantStatus(t, "dry run", dry, http.StatusOK)
	d := decodeInto[landedAnswer](t, dry.body)
	if d.ImportID == uuid.Nil || len(d.Results) != 2 || d.Results[0].ID != "" ||
		d.Results[0].State != bulkimport.StateCreated || d.Results[1].State != bulkimport.StateIncomplete {
		t.Fatalf("dry run = %s", dry.body)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM crm.crm_leads WHERE import_id = $1`, d.ImportID); n != 0 {
		t.Fatalf("a dry run wrote %d leads", n)
	}

	res := w.commit(t, d.ImportID, rows...)
	if got := states(res); got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateIncomplete {
		t.Fatalf("states = %v", got)
	}
	for _, r := range res.Results {
		l := w.lead(t, r.ID)
		if l.Source != "imported" || l.Stage != "converted" || l.ImportID != d.ImportID.String() {
			t.Fatalf("lead %s = source %q stage %q import %q", r.SourceKey, l.Source, l.Stage, l.ImportID)
		}
	}
	if l := w.lead(t, res.Results[1].ID); len(l.MissingFields) != 1 || l.MissingFields[0].Field != "phone" {
		t.Fatalf("C2 missing_fields = %+v, want phone", l.MissingFields)
	}
	if l := w.lead(t, res.Results[0].ID); l.StateCode != "08" || l.PhoneE164 == nil || *l.PhoneE164 != "+919829012345" {
		t.Fatalf("C1 state %q phone %v, want 08 (the GSTIN's) and +919829012345", l.StateCode, l.PhoneE164)
	}

	acc := w.f.doWithHeaders(t, http.MethodGet, "/api/v1/orders/customer-accounts/"+res.Results[0].ID, w.owner.AccessToken, nil, w.headers)
	w.f.wantStatus(t, "GET account", acc, http.StatusOK)
	a := decodeInto[ordersports.CustomerAccountDto](t, acc.body)
	if a.Version != 1 || a.TermsDays == nil || *a.TermsDays != 30 || a.LimitPaise == nil || *a.LimitPaise != 5000000 {
		t.Fatalf("account = %s", acc.body)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.customer_accounts WHERE customer_lead_id = $1`, res.Results[1].ID); n != 0 {
		t.Fatalf("a row without credit values has %d accounts", n)
	}

	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM tasks.work_items WHERE lead_id = ANY($1::uuid[])`,
		[]string{res.Results[0].ID, res.Results[1].ID}); n != 0 {
		t.Fatalf("the tasks module holds %d tasks for imported customers", n)
	}
	events := eventTypes(t, w.f.Pool)
	if events["crm.lead_converted.v1"] != 0 || events[ordersevents.TopicCustomerAccountsImportedV1] != 1 {
		t.Fatalf("outbox events = %v, want one %s and no crm.lead_converted.v1", events, ordersevents.TopicCustomerAccountsImportedV1)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM imports.source_keys WHERE import_id = $1 AND kind = 'customer_accounts'`, d.ImportID); n != 2 {
		t.Fatalf("claimed keys = %d, want 2", n)
	}
}

func TestImportCustomerAccounts_TwoCustomersWithoutPhoneBothLand(t *testing.T) {
	w := newCustomersWorld(t, "custnophone")
	importID := uuid.New()
	res := w.commit(t, importID,
		orderscommand.ImportCustomerRow{Key: "N1", Name: "Mehta Drugs"},
		orderscommand.ImportCustomerRow{Key: "N2", Name: "Jain Medicos"})
	if got := states(res); got[0] != bulkimport.StateIncomplete || got[1] != bulkimport.StateIncomplete {
		t.Fatalf("states = %v, want both incomplete", got)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM crm.crm_leads WHERE import_id = $1 AND phone_e164 IS NULL`, importID); n != 2 {
		t.Fatalf("leads without a phone = %d, want 2", n)
	}
}

// Task 3's review: a phone an earlier chunk landed, or a lead typed in by hand holds, fails only the row
// that repeats it, naming the row and the lead; the rest of the chunk lands.
func TestE2E_CustomerAccountsBulk_APhoneAlreadyHeldFailsOnlyItsRow(t *testing.T) {
	w := newCustomersWorld(t, "custphone")
	created := w.f.doWithHeaders(t, http.MethodPost, "/api/v1/crm/leads", w.owner.AccessToken,
		crmports.CreateLeadRequest{ContactName: "Walk-in Chemist", PhoneE164: "+919829099999", Pincode: "302001"},
		map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": w.headers["X-Forwarded-For"]})
	w.f.wantStatus(t, "create lead", created, http.StatusCreated)
	handTyped := decodeInto[crmports.CreateLeadResponse](t, created.body).ID

	importID := uuid.New()
	first := w.commit(t, importID, orderscommand.ImportCustomerRow{Key: "P1", Name: "Sharma Medicals", Phone: "9829012345"})
	second := w.commit(t, importID,
		orderscommand.ImportCustomerRow{Key: "P2", Name: "Sharma Medicals Branch", Phone: "+91 98290 12345"},
		orderscommand.ImportCustomerRow{Key: "P3", Name: "Gupta Pharma", Phone: "9829054321"},
		orderscommand.ImportCustomerRow{Key: "P4", Name: "Walk-in Chemist", Phone: "09829099999"})
	if got := states(second); got[0] != bulkimport.StateToFix || got[1] != bulkimport.StateIncomplete || got[2] != bulkimport.StateToFix {
		t.Fatalf("states = %v", got)
	}
	for i, holder := range map[int]string{0: first.Results[0].ID, 2: handTyped} {
		want := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: "phone", RecordID: holder}
		if len(second.Results[i].Reasons) != 1 || second.Results[i].Reasons[0].Code != want.Code ||
			second.Results[i].Reasons[0].RecordID != want.RecordID || second.Results[i].Reasons[0].Field != want.Field {
			t.Fatalf("row %d reasons = %+v, want %+v", i, second.Results[i].Reasons, want)
		}
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM imports.inbox_rows WHERE import_id = $1 AND status = 'open'`, importID); n != 2 {
		t.Fatalf("open inbox rows = %d, want 2 (P2, P4)", n)
	}
}

// LeadKart staff import inside an impersonation session: the operator is the author of the lead and
// of the account's history, never a member.
func TestE2E_CustomerAccountsBulk_ByAnOperator(t *testing.T) {
	w := newCustomersWorld(t, "custop")
	p := permission.IdentityPermissions
	opTok := mintOperatorJWTExact(t, w.f.Issuer, w.f.persons, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := w.f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: w.owner.TenantID, Reason: "customer import", DurationMinutes: 30})
	if sess.status != http.StatusCreated {
		t.Fatalf("create session: %d %s", sess.status, sess.body)
	}
	var out ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(sess.body, &out); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	importID := uuid.New()
	r := w.send(t, out.AccessToken, false, importID, orderscommand.ImportCustomerRow{Key: "O1", Name: "Sharma Medicals", TermsDays: "15"})
	w.f.wantStatus(t, "operator commit", r, http.StatusOK)
	res := decodeInto[landedAnswer](t, r.body)
	id := res.Results[0].ID
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM crm.crm_leads WHERE id = $1 AND created_by_membership_id IS NULL AND operator_person_id IS NOT NULL`, id); n != 1 {
		t.Fatalf("lead authored by the operator: %d rows, want 1", n)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.customer_account_history WHERE customer_lead_id = $1 AND created_by_membership_id IS NULL AND operator_person_id IS NOT NULL`, id); n != 1 {
		t.Fatalf("account history authored by the operator: %d rows, want 1", n)
	}
}

// A failing account insert (a real one: a trigger refuses it) rolls the whole chunk back: its leads,
// its claims and its event are gone with it.
func TestImportCustomerAccounts_LeadAndAccountCommitTogether(t *testing.T) {
	w := newCustomersWorld(t, "custtx")
	ownerDo(t, w.f.Pool, func(conn *pgx.Conn) error {
		for _, s := range []string{
			`CREATE OR REPLACE FUNCTION orders.lk_fail_account() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected account failure'; END $$`,
			`CREATE TRIGGER lk_fail_account BEFORE INSERT ON orders.customer_accounts FOR EACH ROW EXECUTE FUNCTION orders.lk_fail_account()`,
		} {
			if _, err := conn.Exec(t.Context(), s); err != nil {
				return err
			}
		}
		return nil
	})
	importID := uuid.New()
	r := w.send(t, w.owner.AccessToken, false, importID,
		orderscommand.ImportCustomerRow{Key: "T1", Name: "Sharma Medicals", CreditLimit: "1000"},
		orderscommand.ImportCustomerRow{Key: "T2", Name: "Gupta Pharma"})
	w.f.wantStatus(t, "commit with a failing account insert", r, http.StatusInternalServerError)
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM crm.crm_leads WHERE import_id = $1`, importID); n != 0 {
		t.Fatalf("the failed chunk left %d leads", n)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM imports.source_keys WHERE import_id = $1`, importID); n != 0 {
		t.Fatalf("the failed chunk left %d claims", n)
	}
	if n := eventTypes(t, w.f.Pool)[ordersevents.TopicCustomerAccountsImportedV1]; n != 0 {
		t.Fatalf("the failed chunk left %d events", n)
	}
}

// A retry from the Import inbox runs inside the caller's transaction: it lands what it can, holds
// nothing (the inbox keeps its own row) and its event says it is a retry.
func TestImportCustomerAccounts_RetryJoinsTheTransactionAndHoldsNothing(t *testing.T) {
	w := newCustomersWorld(t, "custretry")
	tid := tenant.ID(w.owner.TenantID)
	importID := uuid.New()
	var res bulkimport.LandingResult
	err := pg.NewTransactor(w.f.Pool).WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
		var err error
		res, err = w.orders.Commands.ImportCustomerAccounts.Handle(ctx, orderscommand.ImportCustomerAccountsCommand{
			TenantID: tid, Actor: bulkimport.Actor{MembershipID: uuid.MustParse(w.owner.MembershipID)}, Retry: true,
			Request: bulkimport.LandingRequest[orderscommand.ImportCustomerRow]{ImportID: importID, FileName: "customers.xlsx",
				Rows: []orderscommand.ImportCustomerRow{{Key: "R1", Name: "Sharma Medicals"}, {Key: "R2", Name: ""}}},
		})
		return err
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if res.Rows[0].State != bulkimport.StateIncomplete || res.Rows[1].State != bulkimport.StateToFix {
		t.Fatalf("states = %+v", res.Rows)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM imports.inbox_rows WHERE tenant_id = $1`, w.owner.TenantID); n != 0 {
		t.Fatalf("a retry held %d rows", n)
	}
	var retries int
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, w.f.Pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != ordersevents.TopicCustomerAccountsImportedV1 {
			continue
		}
		var evt ordersevents.CustomerAccountsImportedV1
		if err := json.Unmarshal(row.Message.Payload, &evt); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if !evt.Retry || evt.Failed != 0 || evt.Created != 1 {
			t.Fatalf("event = %+v, want a retry, created 1, failed 0", evt.ChunkFacts)
		}
		retries++
	}
	if retries != 1 {
		t.Fatalf("retry events = %d, want 1", retries)
	}
}

// A retry from the Import inbox meets a phone a lead holds exactly as a landing does: the row is to fix,
// clashing with the lead that holds it, and the inbox's transaction goes on (no error).
func TestImportCustomerAccounts_ARetryWhosePhoneALeadHoldsIsToFix(t *testing.T) {
	w := newCustomersWorld(t, "custretryphone")
	holder := w.commit(t, uuid.New(), orderscommand.ImportCustomerRow{Key: "H1", Name: "Sharma Medicals", Phone: "9829012345"}).Results[0].ID
	tid := tenant.ID(w.owner.TenantID)
	var res bulkimport.LandingResult
	err := pg.NewTransactor(w.f.Pool).WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
		var err error
		res, err = w.orders.Commands.ImportCustomerAccounts.Handle(ctx, retryOf(w, tid,
			orderscommand.ImportCustomerRow{Key: "R1", Name: "Sharma Medicals Branch", Phone: "+91 98290 12345"}))
		return err
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := res.Rows[0]; got.State != bulkimport.StateToFix || len(got.Reasons) != 1 || got.Reasons[0].Code != bulkimport.CodeClashesWith ||
		got.Reasons[0].Field != "phone" || got.Reasons[0].RecordID != holder {
		t.Fatalf("row = %+v, want to_fix, clashes_with %s on phone", got, holder)
	}
}

// A retry whose phone a lead takes after the pre-check (the bridge's pre-check sees nothing here) is
// bulkimport.ErrConflict, answered 409: the inbox's transaction is spoilt and cannot run the chunk again,
// so the caller retries; never a 500.
func TestImportCustomerAccounts_ARetryThatLosesItsPhoneIsAConflict(t *testing.T) {
	w := newCustomersWorld(t, "custretryrace")
	w.commit(t, uuid.New(), orderscommand.ImportCustomerRow{Key: "H1", Name: "Sharma Medicals", Phone: "9829012345"})
	tid := tenant.ID(w.owner.TenantID)
	tx := pg.NewTransactor(w.f.Pool)
	leads := crmadapters.NewCrmLeadRepository(w.f.Pool, tx)
	h := orderscommand.NewImportCustomerAccountsHandler(tx,
		blindToPhones{bridges.CustomerLeads{Phones: crmquery.NewLeadsByPhoneHandler(leads), Import: crmcommand.NewImportCustomerLeadsHandler(leads, time.Now)}},
		ordersadapters.NewCustomerAccountRepository(w.f.Pool, tx), importLedger(buildImportsApp(w.f.Pool, time.Now)),
		ordersadapters.NewOutboxEnqueuer(), openBudget{}, time.Now, func() string { return ids.NewV7().String() }, ids.NewV7)
	err := tx.WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
		_, err := h.Handle(ctx, retryOf(w, tid, orderscommand.ImportCustomerRow{Key: "R1", Name: "Sharma Medicals Branch", Phone: "9829012345"}))
		return err
	})
	if !errors.Is(err, bulkimport.ErrConflict) {
		t.Fatalf("retry = %v, want bulkimport.ErrConflict", err)
	}
	rec := httptest.NewRecorder()
	if !bulkimport.WriteError(rec, err) || rec.Code != http.StatusConflict {
		t.Fatalf("answered %d, want 409", rec.Code)
	}
}

// blindToPhones is the bridge with a pre-check that finds no phone taken: a lead that took one after it.
type blindToPhones struct{ bridges.CustomerLeads }

func (blindToPhones) PhonesTaken(context.Context, tenant.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

// retryOf is a retry from the Import inbox of rows, by the owner.
func retryOf(w *customersWorld, tid tenant.ID, rows ...orderscommand.ImportCustomerRow) orderscommand.ImportCustomerAccountsCommand {
	return orderscommand.ImportCustomerAccountsCommand{
		TenantID: tid, Actor: bulkimport.Actor{MembershipID: uuid.MustParse(w.owner.MembershipID)}, Retry: true,
		Request: bulkimport.LandingRequest[orderscommand.ImportCustomerRow]{ImportID: uuid.New(), FileName: "customers.xlsx", Rows: rows},
	}
}
