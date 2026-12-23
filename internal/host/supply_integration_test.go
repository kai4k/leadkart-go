//go:build integration

// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
//   Postgres; there is no clock-only seam to fake.
// arch-test:no-parallel — each test owns its fixture and the shared outbox.
// arch-test:no-timeout-needed — bounded by the fixture's own deadlines.

package host_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

// verifyBody is what staff send to verify a contact: the standard tier, consent confirmed on the call.
var verifyBody = platformports.VerifyUnverifiedContactRequest{Tier: "standard", ConsentGiven: true}

// The console reads the whole contact and its calls; the list is oldest first and filters by state, by callback and by what staff type.
func TestHTTP_Supply_ContactDetailAndCalls(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	first, second := hosttest.SupplyForm("Alpha Pharma Traders"), hosttest.SupplyForm("Beta Pharma Traders")
	a := f.CreateContact(t, op, first)
	b := f.CreateContact(t, op, second)
	for _, outcome := range []string{"no_answer", "no_answer"} {
		if c := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+a.ID+"/calls", op, platformports.LogVerificationCallRequest{Outcome: outcome, Notes: "rang out"}); c.Status != http.StatusCreated {
			t.Fatalf("log call: %d %s", c.Status, c.Body)
		}
	}

	d := f.ContactDetail(t, op, a.ID)
	if d.ContactName != first.ContactName || d.MobileE164 != first.MobileE164 || d.Street != first.Street || d.Email != first.Email {
		t.Errorf("detail = %+v, want the whole form, personal data included", d)
	}
	if d.State != "in_call" || d.CallsCount != 2 || d.PlatformLeadID != nil || d.DoNotContact || len(d.Duplicates) != 0 {
		t.Errorf("detail state %q, calls %d, lead %v, mark %v, duplicates %v; want in_call, 2, no lead, no mark, none", d.State, d.CallsCount, d.PlatformLeadID, d.DoNotContact, d.Duplicates)
	}
	r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.ContactsPath+"/"+a.ID+"/calls?page_size=1", op, nil)
	var calls platformports.ListContactCallsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &calls) != nil || len(calls.Items) != 1 || !calls.HasMore || calls.Sort != "logged_at:desc" {
		t.Fatalf("calls page: %d %s", r.Status, r.Body)
	}
	if calls.Items[0].Outcome != "no_answer" || calls.Items[0].Notes != "rang out" || calls.Items[0].CallbackWindow != nil || calls.Items[0].LoggedByMembershipID == "" {
		t.Errorf("call = %+v", calls.Items[0])
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.ContactsPath+"/"+a.ID+"/calls?cursor="+calls.NextCursor+"&sort=logged_at:asc", op, nil); r.Status != http.StatusBadRequest {
		t.Errorf("a cursor of another sort = %d %s, want 400", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.ContactsPath+"/"+b.ID+"/calls", op, nil); r.Status != http.StatusOK {
		t.Errorf("calls of a contact with none = %d", r.Status)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.ContactsPath+"/0190f1e2-0000-7000-8000-00000000ffff", op, nil); r.Status != http.StatusNotFound {
		t.Errorf("unknown contact = %d, want 404", r.Status)
	}

	// the list: oldest first by default, then the filters
	listIDs := func(q string) []string {
		t.Helper()
		r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.ContactsPath+q, op, nil)
		var l platformports.ListUnverifiedContactsResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &l) != nil {
			t.Fatalf("list %s: %d %s", q, r.Status, r.Body)
		}
		var out []string
		for _, it := range l.Items {
			out = append(out, it.ID)
		}
		return out
	}
	if got := listIDs("?sort=created_at:asc"); len(got) != 2 || got[0] != a.ID || got[1] != b.ID {
		t.Errorf("oldest first = %v, want [%s %s]", got, a.ID, b.ID)
	}
	if got := listIDs(""); len(got) != 2 || got[0] != a.ID {
		t.Errorf("default order = %v, want oldest first", got)
	}
	if got := listIDs("?sort=created_at:desc"); len(got) != 2 || got[0] != b.ID {
		t.Errorf("newest first = %v", got)
	}
	if got := listIDs("?state=new"); len(got) != 1 || got[0] != b.ID {
		t.Errorf("state=new = %v, want only B", got)
	}
	if got := listIDs("?state=new&state=in_call"); len(got) != 2 {
		t.Errorf("two states = %v, want both", got)
	}
	if got := listIDs("?q=" + second.MobileE164); len(got) != 1 || got[0] != b.ID {
		t.Errorf("q by mobile = %v, want only B", got)
	}
	if got := listIDs("?q=alpha"); len(got) != 1 || got[0] != a.ID {
		t.Errorf("q by name prefix = %v, want only A", got)
	}
	if got := listIDs("?callback_due=true"); len(got) != 0 {
		t.Errorf("callback_due = %v, want none", got)
	}
	if got := listIDs("?sort=callback_at:asc"); len(got) != 0 {
		t.Errorf("the callback queue = %v, want none while nobody is busy", got)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.ContactsPath+"?state=nonsense", op, nil); r.Status != http.StatusBadRequest {
		t.Errorf("state=nonsense = %d, want 400", r.Status)
	}
}

// A number a live contact or a lead holds is refused on create and on edit, naming the holder; a rejected one only warns.
func TestHTTP_Supply_DuplicateMobile(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	live := hosttest.SupplyForm("Live Pharma Traders")
	liveID := f.CreateContact(t, op, live).ID

	dupBody := func(r hosttest.HttpResp) (kind, id string) {
		t.Helper()
		var p struct {
			Error      string `json:"error"`
			HolderKind string `json:"holder_kind"`
			HolderID   string `json:"holder_id"`
		}
		if r.Status != http.StatusConflict || json.Unmarshal(r.Body, &p) != nil || p.Error != "contact_duplicate" {
			t.Fatalf("want 409 contact_duplicate, got %d %s", r.Status, r.Body)
		}
		return p.HolderKind, p.HolderID
	}
	same := hosttest.SupplyForm("Another Pharma Traders")
	same.MobileE164 = live.MobileE164
	if kind, id := dupBody(f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath, op, same)); kind != "contact" || id != liveID {
		t.Errorf("duplicate of a live contact names %s %s, want contact %s", kind, id, liveID)
	}

	// a lead holds its number
	verified := hosttest.SupplyForm("Verified Pharma Traders")
	_, leadID := f.VerifiedContact(t, op, verified)
	same.MobileE164 = verified.MobileE164
	if kind, id := dupBody(f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath, op, same)); kind != "lead" || id != leadID {
		t.Errorf("duplicate of a lead names %s %s, want lead %s", kind, id, leadID)
	}

	// an edit onto a held number
	other := f.CreateContact(t, op, hosttest.SupplyForm("Third Pharma Traders"))
	edit := hosttest.SupplyForm("Third Pharma Traders")
	edit.MobileE164 = live.MobileE164
	if kind, id := dupBody(f.Id.AuthedJSON(t, http.MethodPatch, hosttest.ContactsPath+"/"+other.ID, op, edit)); kind != "contact" || id != liveID {
		t.Errorf("edit onto a held number names %s %s, want contact %s", kind, id, liveID)
	}
	// an edit onto a free number, and one that changes only the name
	edit.MobileE164 = hosttest.SupplyForm("x").MobileE164
	r := f.Id.AuthedJSON(t, http.MethodPatch, hosttest.ContactsPath+"/"+other.ID, op, edit)
	var d platformports.ContactDetailDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &d) != nil || d.MobileE164 != edit.MobileE164 {
		t.Fatalf("edit onto a free number: %d %s", r.Status, r.Body)
	}
	// an invalid form names its field
	bad := edit
	bad.Pincode = "12"
	if r := f.Id.AuthedJSON(t, http.MethodPatch, hosttest.ContactsPath+"/"+other.ID, op, bad); r.Status != http.StatusUnprocessableEntity || !hosttest.JsonHasField(r.Body, "pincode") {
		t.Errorf("invalid pincode: %d %s, want 422 naming pincode", r.Status, r.Body)
	}

	// a rejected contact's number is free again, with a warning
	rej := f.CreateContact(t, op, hosttest.SupplyForm("Rejected Pharma Traders"))
	rejForm := f.ContactDetail(t, op, rej.ID)
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+rej.ID+"/reject", op, platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "wrong number"}); r.Status != http.StatusOK {
		t.Fatalf("reject: %d %s", r.Status, r.Body)
	}
	again := hosttest.SupplyForm("Rejected Pharma Again")
	again.MobileE164 = rejForm.MobileE164
	r = f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath, op, again)
	var created platformports.CreateUnverifiedContactResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil || len(created.Warnings) != 1 || created.Warnings[0] != "previously_rejected" {
		t.Fatalf("create over a rejected number: %d %s, want 201 with the previously_rejected warning", r.Status, r.Body)
	}
	if created.State != "new" || created.ContactName != again.ContactName || len(created.Duplicates) != 1 || created.Duplicates[0].State != "rejected" {
		t.Errorf("the 201 body = %+v, want the new contact as its GET answers it, with the rejected holder", created.ContactDetailDto)
	}
	if d := f.ContactDetail(t, op, created.ID); len(d.Duplicates) != 1 || d.Duplicates[0].Kind != "contact" || d.Duplicates[0].ID != rej.ID || d.Duplicates[0].State != "rejected" {
		t.Errorf("duplicates of the new contact = %+v, want the rejected one", d.Duplicates)
	}
	// a verified contact can no longer be edited
	vContact, _ := f.VerifiedContact(t, op, hosttest.SupplyForm("Closed Pharma Traders"))
	if r := f.Id.AuthedJSON(t, http.MethodPatch, hosttest.ContactsPath+"/"+vContact, op, hosttest.SupplyForm("Closed Pharma Traders")); r.Status != http.StatusConflict || !hosttest.JsonHasCode(r.Body, "contact_not_editable") {
		t.Errorf("edit of a verified contact: %d %s, want 409 contact_not_editable", r.Status, r.Body)
	}
}

// The mark stops calls and verify, takes the lead off the marketplace (by event), is not undone by lifting it, and leaves a
// purchase already made as it was.
func TestHTTP_Supply_DoNotContactUnlistsTheLead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	buyer := f.BuyerWithAllowance(t, "dncbuyer", 5)

	// a contact in the queue: the mark blocks calls
	queued := f.CreateContact(t, op, hosttest.SupplyForm("Queued Pharma Traders")).ID
	mark := func(contact, action string) hosttest.HttpResp {
		return f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+contact+"/"+action, op, platformports.DoNotContactRequest{Reason: "asked us to stop calling"})
	}
	if r := mark(queued, "do-not-contact"); r.Status != http.StatusOK {
		t.Fatalf("mark: %d %s", r.Status, r.Body)
	}
	if d := f.ContactDetail(t, op, queued); !d.DoNotContact || !d.DoNotContactMark.On || d.DoNotContactMark.Reason != "asked us to stop calling" || d.DoNotContactMark.SetByMembershipID == nil {
		t.Errorf("marked contact = %+v", d.DoNotContactMark)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+queued+"/calls", op, platformports.LogVerificationCallRequest{Outcome: "no_answer"}); r.Status != http.StatusConflict || !hosttest.JsonHasCode(r.Body, "do_not_contact") {
		t.Errorf("a call on a marked contact: %d %s, want 409 do_not_contact", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+queued+"/verify", op, verifyBody); r.Status != http.StatusConflict || !hosttest.JsonHasCode(r.Body, "do_not_contact") {
		t.Errorf("verify of a marked contact: %d %s, want 409 do_not_contact", r.Status, r.Body)
	}

	// a listed lead comes off the marketplace once its contact is marked; lifting does not list it again
	contact, lead := f.VerifiedContact(t, op, hosttest.SupplyForm("Listed Pharma Traders"))
	leadStatus := func() int {
		return f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+lead, buyer.AccessToken, nil).Status
	}
	if got := leadStatus(); got != http.StatusOK {
		t.Fatalf("before the mark the lead is %d, want 200", got)
	}
	if r := mark(contact, "do-not-contact"); r.Status != http.StatusOK {
		t.Fatalf("mark the verified contact: %d %s", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the lead to leave the marketplace", func() bool { return leadStatus() == http.StatusNotFound })
	if r := mark(contact, "do-not-contact/lift"); r.Status != http.StatusOK {
		t.Fatalf("lift: %d %s", r.Status, r.Body)
	}
	if d := f.ContactDetail(t, op, contact); d.DoNotContact {
		t.Error("the mark is still on after lifting")
	}
	hosttest.WaitFor(t, "the outbox to drain after the lift", func() bool { return len(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) == 0 })
	if got := leadStatus(); got != http.StatusNotFound {
		t.Errorf("after lifting the lead is %d, want it still off the marketplace (404)", got)
	}

	// a purchase made before the mark is untouched by it
	_, owned := f.VerifiedContact(t, op, hosttest.SupplyForm("Owned Pharma Traders"))
	ownedContact := f.ContactIDOfLead(t, op, owned)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, buyer, owned))
	f.WaitPurchase(t, buyer, id, "confirmed")
	if r := mark(ownedContact, "do-not-contact"); r.Status != http.StatusOK {
		t.Fatalf("mark the sold contact: %d %s", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the outbox to drain after the second mark", func() bool { return len(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) == 0 })
	if st, p := f.Purchase(t, buyer, id); st != http.StatusOK || p.State != "confirmed" {
		t.Errorf("the purchase after the mark = %d %q, want it confirmed", st, p.State)
	}
	if got := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+owned, buyer.AccessToken, nil).Status; got != http.StatusOK {
		t.Errorf("the buyer's own lead after the mark = %d, want 200 (an owner keeps seeing it)", got)
	}
}

// The same X-Command-Id answers the first answer and writes nothing again.
func TestHTTP_Supply_EditReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	c := f.CreateContact(t, op, hosttest.SupplyForm("Replay Pharma Traders"))
	edit := hosttest.SupplyForm("Replay Pharma Renamed")
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0001"}
	first := f.Id.DoWithHeaders(t, http.MethodPatch, hosttest.ContactsPath+"/"+c.ID, op, edit, hdr)
	second := f.Id.DoWithHeaders(t, http.MethodPatch, hosttest.ContactsPath+"/"+c.ID, op, edit, hdr)
	if first.Status != http.StatusOK || second.Status != http.StatusOK || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
		t.Fatalf("first %d %s, replay %d %s", first.Status, first.Body, second.Status, second.Body)
	}
	if got := hosttest.CountEvents(t, f, "platform.unverified_contact_edited.v1"); got != 1 {
		t.Fatalf("edit events = %d, want 1", got)
	}
}

func TestHTTP_Supply_DoNotContactSetAndLiftReplayWriteOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	c := f.CreateContact(t, op, hosttest.SupplyForm("Mark Replay Traders"))
	body := platformports.DoNotContactRequest{Reason: "asked us to stop"}
	for _, step := range []struct{ action, id string }{
		{"do-not-contact", "0190f1e2-0000-7000-8000-0000000d0002"},
		{"do-not-contact/lift", "0190f1e2-0000-7000-8000-0000000d0003"},
	} {
		hdr := map[string]string{"X-Command-Id": step.id}
		first := f.Id.DoWithHeaders(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/"+step.action, op, body, hdr)
		second := f.Id.DoWithHeaders(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/"+step.action, op, body, hdr)
		if first.Status != http.StatusOK || second.Status != http.StatusOK || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
			t.Fatalf("%s: first %d %s, replay %d %s", step.action, first.Status, first.Body, second.Status, second.Body)
		}
	}
	if got := hosttest.CountEvents(t, f, "platform.contact_do_not_contact_set.v1"); got != 2 {
		t.Fatalf("mark events = %d, want 2 (one set, one lift)", got)
	}
}

// consoleRoutesInRouter reads the router's own list of console routes ("METHOD /path/{id}") from its source, so a route added
// to AddRoutes without a row in the access table fails the test.
func consoleRoutesInRouter(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "../../internal/platform/ports/http.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse the router: %v", err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		if sel, isSel := call.Fun.(*ast.SelectorExpr); !isSel || sel.Sel.Name != "Handle" {
			return true
		}
		if lit, isLit := call.Args[0].(*ast.BasicLit); isLit && strings.Contains(lit.Value, " /api/v1/platform/unverified-contacts") {
			out = append(out, strings.Trim(lit.Value, `"`))
		}
		return true
	})
	return out
}

// Only platform staff holding the supply permission reach the console: a company, even with the permission in its token, and an
// operator working inside a company's scope are refused, on every route. The table is checked against the router's route list.
func TestHTTP_Supply_OnlyPlatformStaffReachTheConsole(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	c := f.CreateContact(t, op, hosttest.SupplyForm("Guarded Pharma Traders"))
	company := f.Id.RegisterAndLogin(t, "supplyco")
	company.AccessToken = f.MintBuyerTokenWith(t, company, permission.IdentityPermissions.PlatformUnverifiedContacts.Manage)
	noPerm := f.MintPlatformTokenNoSupply(t)

	const base = "POST /api/v1/platform/unverified-contacts"
	routes := map[string]any{
		"GET /api/v1/platform/unverified-contacts": nil,
		base: hosttest.SupplyForm("Guarded Pharma Created"),
		"GET /api/v1/platform/unverified-contacts/{id}":       nil,
		"PATCH /api/v1/platform/unverified-contacts/{id}":     hosttest.SupplyForm("Guarded Pharma Renamed"),
		"GET /api/v1/platform/unverified-contacts/{id}/calls": nil,
		base + "/{id}/calls":                                  platformports.LogVerificationCallRequest{Outcome: "no_answer"},
		base + "/{id}/verify":                                 verifyBody,
		base + "/{id}/reject":                                 platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "x"},
		base + "/{id}/do-not-contact":                         platformports.DoNotContactRequest{Reason: "x"},
		base + "/{id}/do-not-contact/lift":                    platformports.DoNotContactRequest{Reason: "x"},
	}
	inRouter := consoleRoutesInRouter(t)
	for _, r := range inRouter {
		if _, ok := routes[r]; !ok {
			t.Errorf("the router has %q and the access table has no row for it: add one", r)
		}
	}
	for r := range routes {
		if !slices.Contains(inRouter, r) {
			t.Errorf("the access table has a row for %q and the router has no such route", r)
		}
	}
	if len(inRouter) != 10 {
		t.Errorf("the router lists %d console routes, want 10", len(inRouter))
	}

	contactsBefore := f.Id.AuthedJSON(t, http.MethodGet, hosttest.ContactsPath+"?page_size=100", op, nil).Body
	for route, body := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		path := strings.ReplaceAll(pattern, "{id}", c.ID)
		if r := f.Id.DoWithHeaders(t, method, path, company.AccessToken, body, nil); r.Status != http.StatusForbidden {
			t.Errorf("company token, %s = %d %s, want 403", route, r.Status, r.Body)
		}
		if r := f.Id.DoWithHeaders(t, method, path, noPerm, body, nil); r.Status != http.StatusForbidden {
			t.Errorf("platform token without the permission, %s = %d %s, want 403", route, r.Status, r.Body)
		}
		if r := f.Id.DoWithHeaders(t, method, path, op, body, hosttest.ScopeHdr(company.TenantID)); r.Status != http.StatusForbidden || !hosttest.JsonHasCode(r.Body, "tenant_scope_not_supported") {
			t.Errorf("operator inside a company's scope, %s = %d %s, want 403 tenant_scope_not_supported", route, r.Status, r.Body)
		}
	}
	if d := f.ContactDetail(t, op, c.ID); d.ContactName != "Guarded Pharma Traders" || d.DoNotContact || d.State != "new" || d.CallsCount != 0 {
		t.Errorf("the contact changed through a refused route: %+v", d)
	}
	if after := f.Id.AuthedJSON(t, http.MethodGet, hosttest.ContactsPath+"?page_size=100", op, nil).Body; string(after) != string(contactsBefore) {
		t.Errorf("the queue changed through a refused route:\nbefore %s\nafter  %s", contactsBefore, after)
	}
}

// A lead may carry no product ranges or dosage forms, as a contact may: it is created, called, verified, browsed and bought.
func TestHTTP_Supply_ALeadWithNoRangesVerifiesBrowsesAndSells(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	buyer := f.BuyerWithAllowance(t, "norangebuyer", 3)

	for name, mut := range map[string]func(*platformports.CreateUnverifiedContactRequest){
		"null": func(r *platformports.CreateUnverifiedContactRequest) { r.ProductRanges, r.DosageForms = nil, nil },
		"empty": func(r *platformports.CreateUnverifiedContactRequest) {
			r.ProductRanges, r.DosageForms = []string{}, []string{}
		},
	} {
		req := hosttest.SupplyForm("No Range " + name + " Traders")
		mut(&req)
		_, lead := f.VerifiedContact(t, op, req)

		r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+lead, buyer.AccessToken, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("%s: detail of a lead with no ranges = %d %s, want 200", name, r.Status, r.Body)
		}
		var d platformports.MarketplaceLeadDetailDto
		if err := json.Unmarshal(r.Body, &d); err != nil || len(d.ProductRanges) != 0 || len(d.DosageForms) != 0 {
			t.Errorf("%s: ranges = %v, forms = %v, err = %v, want empty lists", name, d.ProductRanges, d.DosageForms, err)
		}
		list := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?q=pune&page_size=100", buyer.AccessToken, nil)
		if list.Status != http.StatusOK || !strings.Contains(string(list.Body), lead) {
			t.Errorf("%s: browse = %d, want 200 listing the lead %s: %s", name, list.Status, lead, list.Body)
		}
		id := hosttest.CreatedID(t, f.RequestPurchase(t, buyer, lead))
		f.WaitPurchase(t, buyer, id, "confirmed")
	}
}

// Staff can close a contact that asked not to be contacted, even one still new: a rejection contacts nobody. The contact ends
// rejected, the mark stays on it, and every later action on it answers its own code, never 500.
func TestHTTP_Supply_ADoNotContactContactInTheQueueCanBeRejected(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	c := f.CreateContact(t, op, hosttest.SupplyForm("Asked Not To Call Traders")).ID

	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+c+"/do-not-contact", op, platformports.DoNotContactRequest{Reason: "asked us to stop"}); r.Status != http.StatusOK {
		t.Fatalf("mark: %d %s", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+c+"/reject", op, platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "wrong number"}); r.Status != http.StatusOK {
		t.Fatalf("reject of a marked new contact: %d %s, want 204", r.Status, r.Body)
	}
	if d := f.ContactDetail(t, op, c); d.State != "rejected" || !d.DoNotContact {
		t.Errorf("after the rejection: state %q, mark on %v; want rejected with the mark kept", d.State, d.DoNotContact)
	}
	for _, rt := range []struct {
		name, path string
		body       any
		status     int
		code       string
	}{
		{"verify", "/verify", verifyBody, http.StatusConflict, "contact_already_terminal"},
		{"a call", "/calls", platformports.LogVerificationCallRequest{Outcome: "no_answer"}, http.StatusConflict, "do_not_contact"},
		{"reject again", "/reject", platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "again"}, http.StatusOK, ""},
		{"an edit", "", hosttest.SupplyForm("Renamed"), http.StatusConflict, "contact_not_editable"},
	} {
		method := http.MethodPost
		if rt.name == "an edit" {
			method = http.MethodPatch
		}
		r := f.Id.AuthedJSON(t, method, hosttest.ContactsPath+"/"+c+rt.path, op, rt.body)
		if r.Status != rt.status || (rt.code != "" && !hosttest.JsonHasCode(r.Body, rt.code)) {
			t.Errorf("%s on a rejected marked contact: %d %s, want %d %s", rt.name, r.Status, r.Body, rt.status, rt.code)
		}
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+c+"/verify", op, verifyBody); r.Status == http.StatusInternalServerError {
		t.Errorf("verify answered 500")
	}
}

// Do-not-contact follows the number: rejecting a marked contact keeps the mark on its phone, so staff cannot register the number
// again (or edit another contact onto it) until the mark is lifted on the contact that holds it.
func TestHTTP_Supply_DoNotContactFollowsTheNumber(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	req := hosttest.SupplyForm("Asked To Stop Traders")
	c := f.CreateContact(t, op, req).ID
	post := func(path string, body any) hosttest.HttpResp {
		return f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+path, op, body)
	}

	if r := post("/"+c+"/do-not-contact", platformports.DoNotContactRequest{Reason: "asked us to stop"}); r.Status != http.StatusOK {
		t.Fatalf("mark: %d %s", r.Status, r.Body)
	}
	if r := post("/"+c+"/reject", platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "wrong number"}); r.Status != http.StatusOK {
		t.Fatalf("reject: %d %s", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath, op, req); r.Status != http.StatusConflict || !hosttest.JsonHasCode(r.Body, "do_not_contact") {
		t.Fatalf("re-create of a marked number after the rejection: %d %s, want 409 do_not_contact", r.Status, r.Body)
	}
	other := f.CreateContact(t, op, hosttest.SupplyForm("Other Traders")).ID
	onto := hosttest.SupplyForm("Other Traders")
	onto.MobileE164 = req.MobileE164
	if r := f.Id.AuthedJSON(t, http.MethodPatch, hosttest.ContactsPath+"/"+other, op, onto); r.Status != http.StatusConflict || !hosttest.JsonHasCode(r.Body, "do_not_contact") {
		t.Errorf("edit onto a marked number: %d %s, want 409 do_not_contact", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPatch, hosttest.ContactsPath+"/"+c, op, hosttest.SupplyForm("Anything")); r.Status != http.StatusConflict {
		t.Errorf("edit of the rejected marked contact: %d %s, want 409", r.Status, r.Body)
	}

	if r := post("/"+c+"/do-not-contact/lift", platformports.DoNotContactRequest{Reason: "they called us back"}); r.Status != http.StatusOK {
		t.Fatalf("lift: %d %s", r.Status, r.Body)
	}
	r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath, op, req)
	var created platformports.CreateUnverifiedContactResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil || len(created.Warnings) != 1 || created.Warnings[0] != "previously_rejected" {
		t.Fatalf("re-create after the lift: %d %s, want 201 with the previously_rejected warning", r.Status, r.Body)
	}
}

// Any word of a multi-word city or a hyphenated range finds the lead in the marketplace search, and the whole hyphenated
// phrase does too.
func TestHTTP_Supply_ASearchFindsAnyWordOfACityOrARange(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	buyer := f.BuyerWithAllowance(t, "wordsbuyer", 3)
	req := hosttest.SupplyForm("Words Traders")
	req.City, req.District, req.ProductRanges = "Navi Mumbai", "Thane", []string{"Anti-Diabetic"}
	_, lead := f.VerifiedContact(t, op, req)
	for _, q := range []string{"mumbai", "navi", "navi+mumbai", "diabetic", "anti", "anti-diabetic"} {
		list := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?page_size=100&q="+q, buyer.AccessToken, nil)
		if list.Status != http.StatusOK || !strings.Contains(string(list.Body), lead) {
			t.Errorf("q=%s: %d, want 200 listing the lead %s: %s", q, list.Status, lead, list.Body)
		}
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?page_size=100&q=pharma", buyer.AccessToken, nil); strings.Contains(string(r.Body), lead) {
		t.Errorf("q=pharma listed the lead; a word that is on no card field must not")
	}
}

// Verify answers the contact at once; the worker step then publishes the lead, with the tier's defaults snapshotted and the
// price override kept. The same X-Command-Id replays the first answer and writes one verification.
func TestHTTP_Supply_VerifyPublishesWithTierAndConsent(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	f.StartPublishStep(t)
	c := f.CreateContact(t, op, hosttest.SupplyForm("Tiered Pharma Traders"))
	override := int64(12345)
	body := platformports.VerifyUnverifiedContactRequest{Tier: "premium", PriceOverridePaisa: &override, GstVerified: true, ConsentGiven: true, PublicNote: "GST seen"}
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0010"}
	first := f.Id.DoWithHeaders(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/verify", op, body, hdr)
	second := f.Id.DoWithHeaders(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/verify", op, body, hdr)
	if first.Status != http.StatusOK || second.Status != http.StatusOK || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
		t.Fatalf("first %d %s, replay %d %s", first.Status, first.Body, second.Status, second.Body)
	}
	var d platformports.ContactDetailDto
	if err := json.Unmarshal(first.Body, &d); err != nil || d.State != "verified" {
		t.Fatalf("verify answer: state %q err %v, want the verified contact", d.State, err)
	}
	if got := f.AwaitLead(t, op, c.ID); got == "" {
		t.Fatal("no lead published")
	}
	// a verify without the consent answer is a field refusal and writes nothing
	n := f.CreateContact(t, op, hosttest.SupplyForm("No Consent Traders"))
	r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+n.ID+"/verify", op, platformports.VerifyUnverifiedContactRequest{Tier: "standard"})
	if r.Status != http.StatusUnprocessableEntity || !hosttest.JsonHasField(r.Body, "consent_given") {
		t.Fatalf("verify without consent: %d %s, want 422 naming consent_given", r.Status, r.Body)
	}
}

// Reject takes a closed reason code and answers the contact; a call logs the consent answer; both replay once.
func TestHTTP_Supply_RejectAndCallReplayWriteOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	c := f.CreateContact(t, op, hosttest.SupplyForm("Reject Replay Traders"))
	yes := true
	call := platformports.LogVerificationCallRequest{Outcome: "no_answer", Notes: "agreed", ConsentGiven: &yes}
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0011"}
	first := f.Id.DoWithHeaders(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/calls", op, call, hdr)
	second := f.Id.DoWithHeaders(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/calls", op, call, hdr)
	if first.Status != http.StatusCreated || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
		t.Fatalf("call: first %d %s, replay %d %s", first.Status, first.Body, second.Status, second.Body)
	}
	if d := f.ContactDetail(t, op, c.ID); d.CallsCount != 1 {
		t.Fatalf("calls = %d, want 1", d.CallsCount)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/reject", op, platformports.RejectUnverifiedContactRequest{ReasonCode: "bogus", Reason: "x"}); r.Status != http.StatusUnprocessableEntity || !hosttest.JsonHasField(r.Body, "reason_code") {
		t.Fatalf("reject with an unknown code: %d %s, want 422 naming reason_code", r.Status, r.Body)
	}
	rej := platformports.RejectUnverifiedContactRequest{ReasonCode: "no_consent", Reason: "declined"}
	hdr = map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0012"}
	first = f.Id.DoWithHeaders(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/reject", op, rej, hdr)
	second = f.Id.DoWithHeaders(t, http.MethodPost, hosttest.ContactsPath+"/"+c.ID+"/reject", op, rej, hdr)
	if first.Status != http.StatusOK || second.Status != http.StatusOK || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
		t.Fatalf("reject: first %d %s, replay %d %s", first.Status, first.Body, second.Status, second.Body)
	}
	if d := f.ContactDetail(t, op, c.ID); d.State != "rejected" || d.RejectionReasonCode != "no_consent" {
		t.Fatalf("after reject: state %q code %q", d.State, d.RejectionReasonCode)
	}
}
