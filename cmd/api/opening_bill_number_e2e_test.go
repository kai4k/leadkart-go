//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// openingReceivableWorld is a company with one customer and the opening receivable an import posted for
// it (posted through Orders' repository, as the import's write does).
type openingReceivableWorld struct {
	f            e2eFixture
	owner        registeredTenant
	headers      map[string]string
	receivableID string
	leadID       string
}

func newOpeningReceivableWorld(t *testing.T, prefix string) *openingReceivableWorld {
	t.Helper()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, prefix)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken,
		crmports.CreateLeadRequest{ContactName: "Sharma Medicals", PhoneE164: uniquePhone(), Pincode: "452001", StateCode: "23"})
	var lead crmports.CreateLeadResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &lead) != nil {
		t.Fatalf("create lead: %d %s", r.status, r.body)
	}
	tid := tenant.ID(owner.TenantID)
	origin, err := bulkimport.NewOrigin(uuid.New(), "C1|INV-88")
	if err != nil {
		t.Fatal(err)
	}
	entry, err := openingreceivable.NewImported(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead.ID, Kind: openingreceivable.KindBill, Number: "INV-88",
		BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), TermsDays: 30, OpenPaise: 250000,
		Actor: membership.ID(owner.MembershipID), Now: time.Now().UTC(),
	}, origin)
	if err != nil {
		t.Fatal(err)
	}
	repo := ordersadapters.NewOpeningReceivableRepository(f.Pool, pg.NewTransactor(f.Pool))
	if err := repo.AddMany(t.Context(), tid, []*openingreceivable.OpeningReceivable{entry}); err != nil {
		t.Fatalf("post the opening receivable: %v", err)
	}
	return &openingReceivableWorld{f: f, owner: owner, headers: map[string]string{"X-Forwarded-For": "198.51.100.18"}, receivableID: entry.ID().String(), leadID: lead.ID}
}

// fieldRefusal is a refusal's code and its per-field errors.
type fieldRefusal struct {
	Error  string              `json:"error"`
	Errors map[string][]string `json:"errors"`
}

// openingGaps is what GET /data-completeness counts of an opening kind (records, incomplete, and those
// missing bill_number) and how many rows the kind's list ?missing=bill_number opens.
func openingGaps(t *testing.T, f e2eFixture, tok string, headers map[string]string, kind completeness.Kind, list string) [4]int64 {
	t.Helper()
	r := f.doWithHeaders(t, http.MethodGet, "/api/v1/data-completeness", tok, nil, headers)
	f.wantStatus(t, "GET data-completeness", r, http.StatusOK)
	dc := decodeInto[homeports.DataCompletenessDto](t, r.body)
	var out [4]int64
	for _, k := range dc.Kinds {
		if k.Kind == kind {
			out[0], out[1] = k.Total, k.Incomplete
		}
	}
	for _, c := range dc.Fields {
		if c.Kind == kind && c.Field == "bill_number" {
			out[2] = c.Records
		}
	}
	r = f.doWithHeaders(t, http.MethodGet, list+"?missing=bill_number", tok, nil, headers)
	f.wantStatus(t, "GET "+list+"?missing=bill_number", r, http.StatusOK)
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(r.body, &page); err != nil {
		t.Fatal(err)
	}
	out[3] = int64(len(page.Items))
	if r := f.doWithHeaders(t, http.MethodGet, list+"?missing=phone", tok, nil, headers); r.status != http.StatusBadRequest ||
		errorCode(t, r.body) != "invalid_missing_filter" {
		t.Fatalf("%s?missing=phone = %d %s, want 400 invalid_missing_filter", list, r.status, r.body)
	}
	return out
}

// wantFieldRefusal fails unless r is status with code and the one field error field: [rule].
func wantFieldRefusal(t *testing.T, what string, r httpResp, status int, code, field, rule string) {
	t.Helper()
	var got fieldRefusal
	if r.status != status || json.Unmarshal(r.body, &got) != nil || got.Error != code ||
		!reflect.DeepEqual(got.Errors, map[string][]string{field: {rule}}) {
		t.Fatalf("%s = %d %s, want %d %s with %s: [%s]", what, r.status, r.body, status, code, field, rule)
	}
}

// Lane OA round 1 (owner 2026-12-14): an opening bill a customer owed, imported without a number, is
// completed in the product. PATCH /api/v1/orders/opening-receivables/{id} fills its number once, gated by
// orders.customers.import (the permission that imported it) and audited; it answers the opening
// receivable as its GET to a caller who may read it (orders.payments.read), 204 to one who may not.
func TestE2E_OpeningReceivableNumber_IsFilledOnce(t *testing.T) {
	t.Parallel()
	w := newOpeningReceivableWorld(t, "oanum")
	tid := tenant.ID(w.owner.TenantID)
	gap, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: w.leadID, Kind: openingreceivable.KindBill,
		BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), TermsDays: 30, OpenPaise: 40000, ImportID: uuid.NewString(),
		Actor: membership.ID(w.owner.MembershipID), Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ordersadapters.NewOpeningReceivableRepository(w.f.Pool, pg.NewTransactor(w.f.Pool)).
		AddMany(t.Context(), tid, []*openingreceivable.OpeningReceivable{gap}); err != nil {
		t.Fatalf("post the bill without a number: %v", err)
	}
	path := "/api/v1/orders/opening-receivables/" + gap.ID().String()
	patch := func(tok, p, number string) httpResp {
		t.Helper()
		return w.f.doWithHeaders(t, http.MethodPatch, p, tok, ordersports.FillOpeningReceivableRequest{BillNumber: &number}, w.headers)
	}
	get := func() ordersports.OpeningReceivableDto {
		t.Helper()
		r := w.f.doWithHeaders(t, http.MethodGet, path, w.owner.AccessToken, nil, w.headers)
		w.f.wantStatus(t, "GET opening receivable", r, http.StatusOK)
		return decodeInto[ordersports.OpeningReceivableDto](t, r.body)
	}
	if got := get().MissingFields; !reflect.DeepEqual(got, []completeness.Gap{{Field: "bill_number", Blocks: []completeness.Action{}}}) {
		t.Fatalf("missing_fields of the bill without a number = %+v, want bill_number (blocks nothing)", got)
	}
	// the data-completeness count and the list's ?missing= filter name it: two open opening bills, one without a number
	const list = "/api/v1/orders/receivables"
	if got := openingGaps(t, w.f, w.owner.AccessToken, w.headers, completeness.KindOpeningReceivable, list); got != [4]int64{2, 1, 1, 1} {
		t.Fatalf("before the fill: [records incomplete bill_number listed] = %v, want [2 1 1 1]", got)
	}

	// the gate: a Sales Executive (no orders.customers.import) is 403
	exec := w.f.createMember(t, w.owner, "oanumexec")
	w.f.assignRole(t, w.owner.AccessToken, exec.membershipID, w.f.roleIDByName(t, w.owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	if r := patch(w.f.loginToken(t, exec.email, exec.password), path, "INV-90"); r.status != http.StatusForbidden {
		t.Fatalf("without orders.customers.import = %d %s, want 403", r.status, r.body)
	}

	// 409 bill_number_taken: the customer's bill of that date holds INV-88; 422 for an empty number
	wantFieldRefusal(t, "a taken number", patch(w.owner.AccessToken, path, "INV-88"), http.StatusConflict, "bill_number_taken", "bill_number", "bill_number_taken")
	wantFieldRefusal(t, "an empty number", patch(w.owner.AccessToken, path, "  "), http.StatusUnprocessableEntity, "validation_failed", "bill_number", "required")

	// 200: the opening receivable as its GET, complete (the 204 of a caller who may not read it is proven in
	// the ports); the same number again changes nothing
	for _, what := range []string{"the fill", "the same number again"} {
		r := patch(w.owner.AccessToken, path, "INV-89")
		w.f.wantStatus(t, what, r, http.StatusOK)
		filled := decodeInto[ordersports.OpeningReceivableDto](t, r.body)
		if filled.Number != "INV-89" || len(filled.MissingFields) != 0 || !reflect.DeepEqual(filled, get()) {
			t.Fatalf("%s = %s, want the GET of the filled bill", what, r.body)
		}
	}

	if got := openingGaps(t, w.f, w.owner.AccessToken, w.headers, completeness.KindOpeningReceivable, list); got != [4]int64{2, 0, 0, 0} {
		t.Fatalf("after the fill: [records incomplete bill_number listed] = %v, want [2 0 0 0]", got)
	}

	// 422 field_already_set: a number already set is imported history, filled or imported
	wantFieldRefusal(t, "another number", patch(w.owner.AccessToken, path, "INV-91"), http.StatusUnprocessableEntity, "field_already_set", "bill_number", "field_already_set")
	wantFieldRefusal(t, "an imported number", patch(w.owner.AccessToken, "/api/v1/orders/opening-receivables/"+w.receivableID, "INV-92"),
		http.StatusUnprocessableEntity, "field_already_set", "bill_number", "field_already_set")

	// 404: no such opening receivable in this company
	if r := patch(w.owner.AccessToken, "/api/v1/orders/opening-receivables/"+uuid.NewString(), "INV-93"); r.status != http.StatusNotFound ||
		errorCode(t, r.body) != "opening_receivable_not_found" {
		t.Fatalf("unknown = %d %s, want 404 opening_receivable_not_found", r.status, r.body)
	}
}

// The payables twin (lane OA round 1): PATCH /api/v1/purchase/opening-payables/{id} fills the number of a
// bill owed to a supplier, imported without one, once; gated by purchase.suppliers.import (the permission
// that imported it) and audited; the answer is GET /purchase/opening-payables/{id} (purchase.payments.read).
func TestE2E_OpeningPayableNumber_IsFilledOnce(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "opnum")
	headers := map[string]string{"X-Forwarded-For": "198.51.100.19"}
	r := f.doWithHeaders(t, http.MethodPost, "/api/v1/purchase/suppliers", owner.AccessToken,
		map[string]any{"name": "Carton Co", "kind": "packing", "state_code": "27"}, headers)
	f.wantStatus(t, "create supplier", r, http.StatusCreated)
	sup := decodeInto[struct {
		ID string `json:"id"`
	}](t, r.body).ID
	tid := tenant.ID(owner.TenantID)
	billDate := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	post := func(number string) openingpayable.ID {
		o, err := openingpayable.New(openingpayable.NewInput{
			ID: openingpayable.ID(uuid.NewString()), TenantID: tid, SupplierID: sup, Kind: openingpayable.KindBill, Number: number,
			BillDate: billDate, TermsDays: 30, OpenPaise: 40000, ImportID: uuid.NewString(), Actor: membership.ID(owner.MembershipID), Now: time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := purchaseadapters.NewOpeningPayableRepository(f.Pool, pg.NewTransactor(f.Pool)).
			AddMany(t.Context(), tid, []*openingpayable.OpeningPayable{o}); err != nil {
			t.Fatalf("post the opening payable: %v", err)
		}
		return o.ID()
	}
	held, gap := post("SB-88"), post("")
	path := "/api/v1/purchase/opening-payables/" + gap.String()
	patch := func(tok, p, number string) httpResp {
		t.Helper()
		return f.doWithHeaders(t, http.MethodPatch, p, tok, purchaseports.FillOpeningPayableRequest{BillNumber: &number}, headers)
	}
	get := func() purchaseports.OpeningPayableDto {
		t.Helper()
		r := f.doWithHeaders(t, http.MethodGet, path, owner.AccessToken, nil, headers)
		f.wantStatus(t, "GET opening payable", r, http.StatusOK)
		return decodeInto[purchaseports.OpeningPayableDto](t, r.body)
	}
	before := get()
	if !reflect.DeepEqual(before.MissingFields, []completeness.Gap{{Field: "bill_number", Blocks: []completeness.Action{}}}) || before.SupplierName != "Carton Co" {
		t.Fatalf("GET of the bill without a number = %+v, want bill_number missing and the supplier's name", before)
	}
	const list = "/api/v1/purchase/payables"
	if got := openingGaps(t, f, owner.AccessToken, headers, completeness.KindOpeningPayable, list); got != [4]int64{2, 1, 1, 1} {
		t.Fatalf("before the fill: [records incomplete bill_number listed] = %v, want [2 1 1 1]", got)
	}

	// the gate: a Sales Executive (no purchase.suppliers.import) is 403
	exec := f.createMember(t, owner, "opnumexec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	if r := patch(f.loginToken(t, exec.email, exec.password), path, "SB-90"); r.status != http.StatusForbidden {
		t.Fatalf("without purchase.suppliers.import = %d %s, want 403", r.status, r.body)
	}

	wantFieldRefusal(t, "a taken number", patch(owner.AccessToken, path, "SB-88"), http.StatusConflict, "bill_number_taken", "bill_number", "bill_number_taken")
	wantFieldRefusal(t, "an empty number", patch(owner.AccessToken, path, ""), http.StatusUnprocessableEntity, "validation_failed", "bill_number", "required")

	// 200: the opening payable as its GET, complete, a new version; the same number again changes nothing
	for _, what := range []string{"the fill", "the same number again"} {
		r := patch(owner.AccessToken, path, "SB-89")
		f.wantStatus(t, what, r, http.StatusOK)
		filled := decodeInto[purchaseports.OpeningPayableDto](t, r.body)
		if filled.Number != "SB-89" || len(filled.MissingFields) != 0 || filled.Version != before.Version+1 || !reflect.DeepEqual(filled, get()) {
			t.Fatalf("%s = %s, want the GET of the filled bill at version %d", what, r.body, before.Version+1)
		}
	}
	if got := openingGaps(t, f, owner.AccessToken, headers, completeness.KindOpeningPayable, list); got != [4]int64{2, 0, 0, 0} {
		t.Fatalf("after the fill: [records incomplete bill_number listed] = %v, want [2 0 0 0]", got)
	}

	wantFieldRefusal(t, "another number", patch(owner.AccessToken, path, "SB-91"), http.StatusUnprocessableEntity, "field_already_set", "bill_number", "field_already_set")
	wantFieldRefusal(t, "an imported number", patch(owner.AccessToken, "/api/v1/purchase/opening-payables/"+held.String(), "SB-92"),
		http.StatusUnprocessableEntity, "field_already_set", "bill_number", "field_already_set")
	if r := patch(owner.AccessToken, "/api/v1/purchase/opening-payables/"+uuid.NewString(), "SB-93"); r.status != http.StatusNotFound ||
		errorCode(t, r.body) != "opening_payable_not_found" {
		t.Fatalf("unknown = %d %s, want 404 opening_payable_not_found", r.status, r.body)
	}
}
