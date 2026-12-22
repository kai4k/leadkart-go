//go:build integration

// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
//   Postgres; there is no clock-only seam to fake.
// arch-test:no-parallel — each test owns its fixture and the shared outbox.
// arch-test:no-timeout-needed — bounded by the fixture's own deadlines.

package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

var supplyMobileSeq atomic.Int64

const contactsPath = "/api/v1/platform/unverified-contacts"

// verifyBody is what staff send to verify a contact: the standard tier, consent confirmed on the call.
var verifyBody = platformports.VerifyUnverifiedContactRequest{Tier: "standard", ConsentGiven: true}

func supplyForm(name string) platformports.CreateUnverifiedContactRequest {
	return platformports.CreateUnverifiedContactRequest{
		ContactName: name, MobileE164: fmt.Sprintf("+9197654%05d", supplyMobileSeq.Add(1)), Email: "supply@pharmacy.test", Pincode: "411001", City: "Pune",
		District: "Pune", State: "Maharashtra", Street: "12 Mill Road", HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic",
		ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
}

func (f platformE2E) createContact(t *testing.T, op string, req platformports.CreateUnverifiedContactRequest) platformports.CreateUnverifiedContactResponse {
	t.Helper()
	r := f.id.authedJSON(t, http.MethodPost, contactsPath, op, req)
	var out platformports.CreateUnverifiedContactResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &out) != nil {
		t.Fatalf("create contact: %d %s", r.status, r.body)
	}
	return out
}

func (f platformE2E) contactDetail(t *testing.T, op, id string) platformports.ContactDetailDto {
	t.Helper()
	r := f.id.authedJSON(t, http.MethodGet, contactsPath+"/"+id, op, nil)
	var d platformports.ContactDetailDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &d) != nil {
		t.Fatalf("contact detail: %d %s", r.status, r.body)
	}
	return d
}

// verifiedContact has staff create, call and verify a contact; it answers the contact's id and its lead's.
func (f platformE2E) verifiedContact(t *testing.T, op string, req platformports.CreateUnverifiedContactRequest) (contactID, leadID string) {
	t.Helper()
	contactID = f.createContact(t, op, req).ID
	if c := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+contactID+"/calls", op, platformports.LogVerificationCallRequest{Outcome: "no_answer", Notes: "rang out"}); c.status != http.StatusCreated {
		t.Fatalf("log call: %d %s", c.status, c.body)
	}
	f.startPublishStep(t)
	return contactID, f.verifyAndAwaitLead(t, op, contactID)
}

// The console reads the whole contact and its calls; the list is oldest first and filters by state, by callback and by what staff type.
func TestE2E_Supply_ContactDetailAndCalls(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	first, second := supplyForm("Alpha Pharma Traders"), supplyForm("Beta Pharma Traders")
	a := f.createContact(t, op, first)
	b := f.createContact(t, op, second)
	for _, outcome := range []string{"no_answer", "no_answer"} {
		if c := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+a.ID+"/calls", op, platformports.LogVerificationCallRequest{Outcome: outcome, Notes: "rang out"}); c.status != http.StatusCreated {
			t.Fatalf("log call: %d %s", c.status, c.body)
		}
	}

	d := f.contactDetail(t, op, a.ID)
	if d.ContactName != first.ContactName || d.MobileE164 != first.MobileE164 || d.Street != first.Street || d.Email != first.Email {
		t.Errorf("detail = %+v, want the whole form, personal data included", d)
	}
	if d.State != "in_call" || d.CallsCount != 2 || d.PlatformLeadID != nil || d.DoNotContact || len(d.Duplicates) != 0 {
		t.Errorf("detail state %q, calls %d, lead %v, mark %v, duplicates %v; want in_call, 2, no lead, no mark, none", d.State, d.CallsCount, d.PlatformLeadID, d.DoNotContact, d.Duplicates)
	}
	r := f.id.authedJSON(t, http.MethodGet, contactsPath+"/"+a.ID+"/calls?page_size=1", op, nil)
	var calls platformports.ListContactCallsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &calls) != nil || len(calls.Items) != 1 || !calls.HasMore || calls.Sort != "logged_at:desc" {
		t.Fatalf("calls page: %d %s", r.status, r.body)
	}
	if calls.Items[0].Outcome != "no_answer" || calls.Items[0].Notes != "rang out" || calls.Items[0].CallbackWindow != nil || calls.Items[0].LoggedByMembershipID == "" {
		t.Errorf("call = %+v", calls.Items[0])
	}
	if r := f.id.authedJSON(t, http.MethodGet, contactsPath+"/"+a.ID+"/calls?cursor="+calls.NextCursor+"&sort=logged_at:asc", op, nil); r.status != http.StatusBadRequest {
		t.Errorf("a cursor of another sort = %d %s, want 400", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodGet, contactsPath+"/"+b.ID+"/calls", op, nil); r.status != http.StatusOK {
		t.Errorf("calls of a contact with none = %d", r.status)
	}
	if r := f.id.authedJSON(t, http.MethodGet, contactsPath+"/0190f1e2-0000-7000-8000-00000000ffff", op, nil); r.status != http.StatusNotFound {
		t.Errorf("unknown contact = %d, want 404", r.status)
	}

	// the list: oldest first by default, then the filters
	listIDs := func(q string) []string {
		t.Helper()
		r := f.id.authedJSON(t, http.MethodGet, contactsPath+q, op, nil)
		var l platformports.ListUnverifiedContactsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &l) != nil {
			t.Fatalf("list %s: %d %s", q, r.status, r.body)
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
	if r := f.id.authedJSON(t, http.MethodGet, contactsPath+"?state=nonsense", op, nil); r.status != http.StatusBadRequest {
		t.Errorf("state=nonsense = %d, want 400", r.status)
	}
}

// A number a live contact or a lead holds is refused on create and on edit, naming the holder; a rejected one only warns.
func TestE2E_Supply_DuplicateMobile(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	live := supplyForm("Live Pharma Traders")
	liveID := f.createContact(t, op, live).ID

	dupBody := func(r httpResp) (kind, id string) {
		t.Helper()
		var p struct {
			Error      string `json:"error"`
			HolderKind string `json:"holder_kind"`
			HolderID   string `json:"holder_id"`
		}
		if r.status != http.StatusConflict || json.Unmarshal(r.body, &p) != nil || p.Error != "contact_duplicate" {
			t.Fatalf("want 409 contact_duplicate, got %d %s", r.status, r.body)
		}
		return p.HolderKind, p.HolderID
	}
	same := supplyForm("Another Pharma Traders")
	same.MobileE164 = live.MobileE164
	if kind, id := dupBody(f.id.authedJSON(t, http.MethodPost, contactsPath, op, same)); kind != "contact" || id != liveID {
		t.Errorf("duplicate of a live contact names %s %s, want contact %s", kind, id, liveID)
	}

	// a lead holds its number
	verified := supplyForm("Verified Pharma Traders")
	_, leadID := f.verifiedContact(t, op, verified)
	same.MobileE164 = verified.MobileE164
	if kind, id := dupBody(f.id.authedJSON(t, http.MethodPost, contactsPath, op, same)); kind != "lead" || id != leadID {
		t.Errorf("duplicate of a lead names %s %s, want lead %s", kind, id, leadID)
	}

	// an edit onto a held number
	other := f.createContact(t, op, supplyForm("Third Pharma Traders"))
	edit := supplyForm("Third Pharma Traders")
	edit.MobileE164 = live.MobileE164
	if kind, id := dupBody(f.id.authedJSON(t, http.MethodPatch, contactsPath+"/"+other.ID, op, edit)); kind != "contact" || id != liveID {
		t.Errorf("edit onto a held number names %s %s, want contact %s", kind, id, liveID)
	}
	// an edit onto a free number, and one that changes only the name
	edit.MobileE164 = supplyForm("x").MobileE164
	r := f.id.authedJSON(t, http.MethodPatch, contactsPath+"/"+other.ID, op, edit)
	var d platformports.ContactDetailDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &d) != nil || d.MobileE164 != edit.MobileE164 {
		t.Fatalf("edit onto a free number: %d %s", r.status, r.body)
	}
	// an invalid form names its field
	bad := edit
	bad.Pincode = "12"
	if r := f.id.authedJSON(t, http.MethodPatch, contactsPath+"/"+other.ID, op, bad); r.status != http.StatusUnprocessableEntity || !jsonHasField(r.body, "pincode") {
		t.Errorf("invalid pincode: %d %s, want 422 naming pincode", r.status, r.body)
	}

	// a rejected contact's number is free again, with a warning
	rej := f.createContact(t, op, supplyForm("Rejected Pharma Traders"))
	rejForm := f.contactDetail(t, op, rej.ID)
	if r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+rej.ID+"/reject", op, platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "wrong number"}); r.status != http.StatusOK {
		t.Fatalf("reject: %d %s", r.status, r.body)
	}
	again := supplyForm("Rejected Pharma Again")
	again.MobileE164 = rejForm.MobileE164
	r = f.id.authedJSON(t, http.MethodPost, contactsPath, op, again)
	var created platformports.CreateUnverifiedContactResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil || len(created.Warnings) != 1 || created.Warnings[0] != "previously_rejected" {
		t.Fatalf("create over a rejected number: %d %s, want 201 with the previously_rejected warning", r.status, r.body)
	}
	if created.State != "new" || created.ContactName != again.ContactName || len(created.Duplicates) != 1 || created.Duplicates[0].State != "rejected" {
		t.Errorf("the 201 body = %+v, want the new contact as its GET answers it, with the rejected holder", created.ContactDetailDto)
	}
	if d := f.contactDetail(t, op, created.ID); len(d.Duplicates) != 1 || d.Duplicates[0].Kind != "contact" || d.Duplicates[0].ID != rej.ID || d.Duplicates[0].State != "rejected" {
		t.Errorf("duplicates of the new contact = %+v, want the rejected one", d.Duplicates)
	}
	// a verified contact can no longer be edited
	vContact, _ := f.verifiedContact(t, op, supplyForm("Closed Pharma Traders"))
	if r := f.id.authedJSON(t, http.MethodPatch, contactsPath+"/"+vContact, op, supplyForm("Closed Pharma Traders")); r.status != http.StatusConflict || !jsonHasCode(r.body, "contact_not_editable") {
		t.Errorf("edit of a verified contact: %d %s, want 409 contact_not_editable", r.status, r.body)
	}
}

func jsonHasCode(body []byte, code string) bool {
	var p struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &p) == nil && p.Error == code
}

func jsonHasField(body []byte, field string) bool {
	var p struct {
		Errors map[string][]string `json:"errors"`
	}
	return json.Unmarshal(body, &p) == nil && len(p.Errors[field]) > 0
}

// The mark stops calls and verify, takes the lead off the marketplace (by event), is not undone by lifting it, and leaves a
// purchase already made as it was.
func TestE2E_Supply_DoNotContactUnlistsTheLead(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	buyer := f.buyerWithAllowance(t, "dncbuyer", 5)

	// a contact in the queue: the mark blocks calls
	queued := f.createContact(t, op, supplyForm("Queued Pharma Traders")).ID
	mark := func(contact, action string) httpResp {
		return f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+contact+"/"+action, op, platformports.DoNotContactRequest{Reason: "asked us to stop calling"})
	}
	if r := mark(queued, "do-not-contact"); r.status != http.StatusOK {
		t.Fatalf("mark: %d %s", r.status, r.body)
	}
	if d := f.contactDetail(t, op, queued); !d.DoNotContact || !d.DoNotContactMark.On || d.DoNotContactMark.Reason != "asked us to stop calling" || d.DoNotContactMark.SetByMembershipID == nil {
		t.Errorf("marked contact = %+v", d.DoNotContactMark)
	}
	if r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+queued+"/calls", op, platformports.LogVerificationCallRequest{Outcome: "no_answer"}); r.status != http.StatusConflict || !jsonHasCode(r.body, "do_not_contact") {
		t.Errorf("a call on a marked contact: %d %s, want 409 do_not_contact", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+queued+"/verify", op, verifyBody); r.status != http.StatusConflict || !jsonHasCode(r.body, "do_not_contact") {
		t.Errorf("verify of a marked contact: %d %s, want 409 do_not_contact", r.status, r.body)
	}

	// a listed lead comes off the marketplace once its contact is marked; lifting does not list it again
	contact, lead := f.verifiedContact(t, op, supplyForm("Listed Pharma Traders"))
	leadStatus := func() int {
		return f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+lead, buyer.AccessToken, nil).status
	}
	if got := leadStatus(); got != http.StatusOK {
		t.Fatalf("before the mark the lead is %d, want 200", got)
	}
	if r := mark(contact, "do-not-contact"); r.status != http.StatusOK {
		t.Fatalf("mark the verified contact: %d %s", r.status, r.body)
	}
	waitFor(t, "the lead to leave the marketplace", func() bool { return leadStatus() == http.StatusNotFound })
	if r := mark(contact, "do-not-contact/lift"); r.status != http.StatusOK {
		t.Fatalf("lift: %d %s", r.status, r.body)
	}
	if d := f.contactDetail(t, op, contact); d.DoNotContact {
		t.Error("the mark is still on after lifting")
	}
	waitFor(t, "the outbox to drain after the lift", func() bool { return len(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) == 0 })
	if got := leadStatus(); got != http.StatusNotFound {
		t.Errorf("after lifting the lead is %d, want it still off the marketplace (404)", got)
	}

	// a purchase made before the mark is untouched by it
	_, owned := f.verifiedContact(t, op, supplyForm("Owned Pharma Traders"))
	ownedContact := f.contactIDOfLead(t, op, owned)
	id := createdID(t, f.requestPurchase(t, buyer, owned))
	f.waitPurchase(t, buyer, id, "confirmed")
	if r := mark(ownedContact, "do-not-contact"); r.status != http.StatusOK {
		t.Fatalf("mark the sold contact: %d %s", r.status, r.body)
	}
	waitFor(t, "the outbox to drain after the second mark", func() bool { return len(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) == 0 })
	if st, p := f.purchase(t, buyer, id); st != http.StatusOK || p.State != "confirmed" {
		t.Errorf("the purchase after the mark = %d %q, want it confirmed", st, p.State)
	}
	if got := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+owned, buyer.AccessToken, nil).status; got != http.StatusOK {
		t.Errorf("the buyer's own lead after the mark = %d, want 200 (an owner keeps seeing it)", got)
	}
}

// contactIDOfLead finds the contact a lead came from: the list shows the lead id on the contact's detail.
func (f platformE2E) contactIDOfLead(t *testing.T, op, leadID string) string {
	t.Helper()
	r := f.id.authedJSON(t, http.MethodGet, contactsPath+"?state=verified&page_size=100", op, nil)
	var l platformports.ListUnverifiedContactsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &l) != nil {
		t.Fatalf("list verified: %d %s", r.status, r.body)
	}
	for _, it := range l.Items {
		if d := f.contactDetail(t, op, it.ID); d.PlatformLeadID != nil && *d.PlatformLeadID == leadID {
			return it.ID
		}
	}
	t.Fatalf("no verified contact holds lead %s", leadID)
	return ""
}

// The same X-Command-Id answers the first answer and writes nothing again.
func TestE2E_Supply_EditReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	c := f.createContact(t, op, supplyForm("Replay Pharma Traders"))
	edit := supplyForm("Replay Pharma Renamed")
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0001"}
	first := f.id.doWithHeaders(t, http.MethodPatch, contactsPath+"/"+c.ID, op, edit, hdr)
	second := f.id.doWithHeaders(t, http.MethodPatch, contactsPath+"/"+c.ID, op, edit, hdr)
	if first.status != http.StatusOK || second.status != http.StatusOK || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
		t.Fatalf("first %d %s, replay %d %s", first.status, first.body, second.status, second.body)
	}
	if got := countEvents(t, f, "platform.unverified_contact_edited.v1"); got != 1 {
		t.Fatalf("edit events = %d, want 1", got)
	}
}

func TestE2E_Supply_DoNotContactSetAndLiftReplayWriteOnce(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	c := f.createContact(t, op, supplyForm("Mark Replay Traders"))
	body := platformports.DoNotContactRequest{Reason: "asked us to stop"}
	for _, step := range []struct{ action, id string }{
		{"do-not-contact", "0190f1e2-0000-7000-8000-0000000d0002"},
		{"do-not-contact/lift", "0190f1e2-0000-7000-8000-0000000d0003"},
	} {
		hdr := map[string]string{"X-Command-Id": step.id}
		first := f.id.doWithHeaders(t, http.MethodPost, contactsPath+"/"+c.ID+"/"+step.action, op, body, hdr)
		second := f.id.doWithHeaders(t, http.MethodPost, contactsPath+"/"+c.ID+"/"+step.action, op, body, hdr)
		if first.status != http.StatusOK || second.status != http.StatusOK || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
			t.Fatalf("%s: first %d %s, replay %d %s", step.action, first.status, first.body, second.status, second.body)
		}
	}
	if got := countEvents(t, f, "platform.contact_do_not_contact_set.v1"); got != 2 {
		t.Fatalf("mark events = %d, want 2 (one set, one lift)", got)
	}
}

func countEvents(t *testing.T, f platformE2E, topic string) int {
	t.Helper()
	n := 0
	for _, et := range messagingtest.EventTypes(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) {
		if et == topic {
			n++
		}
	}
	return n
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
func TestE2E_Supply_OnlyPlatformStaffReachTheConsole(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	c := f.createContact(t, op, supplyForm("Guarded Pharma Traders"))
	company := f.id.registerAndLogin(t, "supplyco")
	company.AccessToken = f.mintBuyerTokenWith(t, company, permission.IdentityPermissions.PlatformUnverifiedContacts.Manage)
	noPerm := f.mintPlatformTokenNoSupply(t)

	const base = "POST /api/v1/platform/unverified-contacts"
	routes := map[string]any{
		"GET /api/v1/platform/unverified-contacts": nil,
		base: supplyForm("Guarded Pharma Created"),
		"GET /api/v1/platform/unverified-contacts/{id}":       nil,
		"PATCH /api/v1/platform/unverified-contacts/{id}":     supplyForm("Guarded Pharma Renamed"),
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

	contactsBefore := f.id.authedJSON(t, http.MethodGet, contactsPath+"?page_size=100", op, nil).body
	for route, body := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		path := strings.ReplaceAll(pattern, "{id}", c.ID)
		if r := f.id.doWithHeaders(t, method, path, company.AccessToken, body, nil); r.status != http.StatusForbidden {
			t.Errorf("company token, %s = %d %s, want 403", route, r.status, r.body)
		}
		if r := f.id.doWithHeaders(t, method, path, noPerm, body, nil); r.status != http.StatusForbidden {
			t.Errorf("platform token without the permission, %s = %d %s, want 403", route, r.status, r.body)
		}
		if r := f.id.doWithHeaders(t, method, path, op, body, scopeHdr(company.TenantID)); r.status != http.StatusForbidden || !jsonHasCode(r.body, "tenant_scope_not_supported") {
			t.Errorf("operator inside a company's scope, %s = %d %s, want 403 tenant_scope_not_supported", route, r.status, r.body)
		}
	}
	if d := f.contactDetail(t, op, c.ID); d.ContactName != "Guarded Pharma Traders" || d.DoNotContact || d.State != "new" || d.CallsCount != 0 {
		t.Errorf("the contact changed through a refused route: %+v", d)
	}
	if after := f.id.authedJSON(t, http.MethodGet, contactsPath+"?page_size=100", op, nil).body; string(after) != string(contactsBefore) {
		t.Errorf("the queue changed through a refused route:\nbefore %s\nafter  %s", contactsBefore, after)
	}
}

// mintPlatformTokenNoSupply is a platform token that holds a marketplace permission but not the supply console's.
func (f platformE2E) mintPlatformTokenNoSupply(t *testing.T) string {
	t.Helper()
	return f.id.mintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse}, false)
}

// A lead may carry no product ranges or dosage forms, as a contact may: it is created, called, verified, browsed and bought.
func TestE2E_Supply_ALeadWithNoRangesVerifiesBrowsesAndSells(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	buyer := f.buyerWithAllowance(t, "norangebuyer", 3)

	for name, mut := range map[string]func(*platformports.CreateUnverifiedContactRequest){
		"null": func(r *platformports.CreateUnverifiedContactRequest) { r.ProductRanges, r.DosageForms = nil, nil },
		"empty": func(r *platformports.CreateUnverifiedContactRequest) {
			r.ProductRanges, r.DosageForms = []string{}, []string{}
		},
	} {
		req := supplyForm("No Range " + name + " Traders")
		mut(&req)
		_, lead := f.verifiedContact(t, op, req)

		r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+lead, buyer.AccessToken, nil)
		if r.status != http.StatusOK {
			t.Fatalf("%s: detail of a lead with no ranges = %d %s, want 200", name, r.status, r.body)
		}
		var d platformports.MarketplaceLeadDetailDto
		if err := json.Unmarshal(r.body, &d); err != nil || len(d.ProductRanges) != 0 || len(d.DosageForms) != 0 {
			t.Errorf("%s: ranges = %v, forms = %v, err = %v, want empty lists", name, d.ProductRanges, d.DosageForms, err)
		}
		list := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?q=pune&page_size=100", buyer.AccessToken, nil)
		if list.status != http.StatusOK || !strings.Contains(string(list.body), lead) {
			t.Errorf("%s: browse = %d, want 200 listing the lead %s: %s", name, list.status, lead, list.body)
		}
		id := createdID(t, f.requestPurchase(t, buyer, lead))
		f.waitPurchase(t, buyer, id, "confirmed")
	}
}

// Staff can close a contact that asked not to be contacted, even one still new: a rejection contacts nobody. The contact ends
// rejected, the mark stays on it, and every later action on it answers its own code, never 500.
func TestE2E_Supply_ADoNotContactContactInTheQueueCanBeRejected(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	c := f.createContact(t, op, supplyForm("Asked Not To Call Traders")).ID

	if r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+c+"/do-not-contact", op, platformports.DoNotContactRequest{Reason: "asked us to stop"}); r.status != http.StatusOK {
		t.Fatalf("mark: %d %s", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+c+"/reject", op, platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "wrong number"}); r.status != http.StatusOK {
		t.Fatalf("reject of a marked new contact: %d %s, want 204", r.status, r.body)
	}
	if d := f.contactDetail(t, op, c); d.State != "rejected" || !d.DoNotContact {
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
		{"an edit", "", supplyForm("Renamed"), http.StatusConflict, "contact_not_editable"},
	} {
		method := http.MethodPost
		if rt.name == "an edit" {
			method = http.MethodPatch
		}
		r := f.id.authedJSON(t, method, contactsPath+"/"+c+rt.path, op, rt.body)
		if r.status != rt.status || (rt.code != "" && !jsonHasCode(r.body, rt.code)) {
			t.Errorf("%s on a rejected marked contact: %d %s, want %d %s", rt.name, r.status, r.body, rt.status, rt.code)
		}
	}
	if r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+c+"/verify", op, verifyBody); r.status == http.StatusInternalServerError {
		t.Errorf("verify answered 500")
	}
}

// Do-not-contact follows the number: rejecting a marked contact keeps the mark on its phone, so staff cannot register the number
// again (or edit another contact onto it) until the mark is lifted on the contact that holds it.
func TestE2E_Supply_DoNotContactFollowsTheNumber(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	req := supplyForm("Asked To Stop Traders")
	c := f.createContact(t, op, req).ID
	post := func(path string, body any) httpResp {
		return f.id.authedJSON(t, http.MethodPost, contactsPath+path, op, body)
	}

	if r := post("/"+c+"/do-not-contact", platformports.DoNotContactRequest{Reason: "asked us to stop"}); r.status != http.StatusOK {
		t.Fatalf("mark: %d %s", r.status, r.body)
	}
	if r := post("/"+c+"/reject", platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "wrong number"}); r.status != http.StatusOK {
		t.Fatalf("reject: %d %s", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodPost, contactsPath, op, req); r.status != http.StatusConflict || !jsonHasCode(r.body, "do_not_contact") {
		t.Fatalf("re-create of a marked number after the rejection: %d %s, want 409 do_not_contact", r.status, r.body)
	}
	other := f.createContact(t, op, supplyForm("Other Traders")).ID
	onto := supplyForm("Other Traders")
	onto.MobileE164 = req.MobileE164
	if r := f.id.authedJSON(t, http.MethodPatch, contactsPath+"/"+other, op, onto); r.status != http.StatusConflict || !jsonHasCode(r.body, "do_not_contact") {
		t.Errorf("edit onto a marked number: %d %s, want 409 do_not_contact", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodPatch, contactsPath+"/"+c, op, supplyForm("Anything")); r.status != http.StatusConflict {
		t.Errorf("edit of the rejected marked contact: %d %s, want 409", r.status, r.body)
	}

	if r := post("/"+c+"/do-not-contact/lift", platformports.DoNotContactRequest{Reason: "they called us back"}); r.status != http.StatusOK {
		t.Fatalf("lift: %d %s", r.status, r.body)
	}
	r := f.id.authedJSON(t, http.MethodPost, contactsPath, op, req)
	var created platformports.CreateUnverifiedContactResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil || len(created.Warnings) != 1 || created.Warnings[0] != "previously_rejected" {
		t.Fatalf("re-create after the lift: %d %s, want 201 with the previously_rejected warning", r.status, r.body)
	}
}

// Any word of a multi-word city or a hyphenated range finds the lead in the marketplace search, and the whole hyphenated
// phrase does too.
func TestE2E_Supply_ASearchFindsAnyWordOfACityOrARange(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	buyer := f.buyerWithAllowance(t, "wordsbuyer", 3)
	req := supplyForm("Words Traders")
	req.City, req.District, req.ProductRanges = "Navi Mumbai", "Thane", []string{"Anti-Diabetic"}
	_, lead := f.verifiedContact(t, op, req)
	for _, q := range []string{"mumbai", "navi", "navi+mumbai", "diabetic", "anti", "anti-diabetic"} {
		list := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?page_size=100&q="+q, buyer.AccessToken, nil)
		if list.status != http.StatusOK || !strings.Contains(string(list.body), lead) {
			t.Errorf("q=%s: %d, want 200 listing the lead %s: %s", q, list.status, lead, list.body)
		}
	}
	if r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?page_size=100&q=pharma", buyer.AccessToken, nil); strings.Contains(string(r.body), lead) {
		t.Errorf("q=pharma listed the lead; a word that is on no card field must not")
	}
}

// Verify answers the contact at once; the worker step then publishes the lead, with the tier's defaults snapshotted and the
// price override kept. The same X-Command-Id replays the first answer and writes one verification.
func TestE2E_Supply_VerifyPublishesWithTierAndConsent(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	f.startPublishStep(t)
	c := f.createContact(t, op, supplyForm("Tiered Pharma Traders"))
	override := int64(12345)
	body := platformports.VerifyUnverifiedContactRequest{Tier: "premium", PriceOverridePaisa: &override, GstVerified: true, ConsentGiven: true, PublicNote: "GST seen"}
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0010"}
	first := f.id.doWithHeaders(t, http.MethodPost, contactsPath+"/"+c.ID+"/verify", op, body, hdr)
	second := f.id.doWithHeaders(t, http.MethodPost, contactsPath+"/"+c.ID+"/verify", op, body, hdr)
	if first.status != http.StatusOK || second.status != http.StatusOK || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
		t.Fatalf("first %d %s, replay %d %s", first.status, first.body, second.status, second.body)
	}
	var d platformports.ContactDetailDto
	if err := json.Unmarshal(first.body, &d); err != nil || d.State != "verified" {
		t.Fatalf("verify answer: state %q err %v, want the verified contact", d.State, err)
	}
	if got := f.awaitLead(t, op, c.ID); got == "" {
		t.Fatal("no lead published")
	}
	// a verify without the consent answer is a field refusal and writes nothing
	n := f.createContact(t, op, supplyForm("No Consent Traders"))
	r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+n.ID+"/verify", op, platformports.VerifyUnverifiedContactRequest{Tier: "standard"})
	if r.status != http.StatusUnprocessableEntity || !jsonHasField(r.body, "consent_given") {
		t.Fatalf("verify without consent: %d %s, want 422 naming consent_given", r.status, r.body)
	}
}

// Reject takes a closed reason code and answers the contact; a call logs the consent answer; both replay once.
func TestE2E_Supply_RejectAndCallReplayWriteOnce(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	c := f.createContact(t, op, supplyForm("Reject Replay Traders"))
	yes := true
	call := platformports.LogVerificationCallRequest{Outcome: "no_answer", Notes: "agreed", ConsentGiven: &yes}
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0011"}
	first := f.id.doWithHeaders(t, http.MethodPost, contactsPath+"/"+c.ID+"/calls", op, call, hdr)
	second := f.id.doWithHeaders(t, http.MethodPost, contactsPath+"/"+c.ID+"/calls", op, call, hdr)
	if first.status != http.StatusCreated || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
		t.Fatalf("call: first %d %s, replay %d %s", first.status, first.body, second.status, second.body)
	}
	if d := f.contactDetail(t, op, c.ID); d.CallsCount != 1 {
		t.Fatalf("calls = %d, want 1", d.CallsCount)
	}
	if r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+c.ID+"/reject", op, platformports.RejectUnverifiedContactRequest{ReasonCode: "bogus", Reason: "x"}); r.status != http.StatusUnprocessableEntity || !jsonHasField(r.body, "reason_code") {
		t.Fatalf("reject with an unknown code: %d %s, want 422 naming reason_code", r.status, r.body)
	}
	rej := platformports.RejectUnverifiedContactRequest{ReasonCode: "no_consent", Reason: "declined"}
	hdr = map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0012"}
	first = f.id.doWithHeaders(t, http.MethodPost, contactsPath+"/"+c.ID+"/reject", op, rej, hdr)
	second = f.id.doWithHeaders(t, http.MethodPost, contactsPath+"/"+c.ID+"/reject", op, rej, hdr)
	if first.status != http.StatusOK || second.status != http.StatusOK || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
		t.Fatalf("reject: first %d %s, replay %d %s", first.status, first.body, second.status, second.body)
	}
	if d := f.contactDetail(t, op, c.ID); d.State != "rejected" || d.RejectionReasonCode != "no_consent" {
		t.Fatalf("after reject: state %q code %q", d.State, d.RejectionReasonCode)
	}
}
