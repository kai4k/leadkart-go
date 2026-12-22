//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the rig stops its router with the test; waits are waitFor (15s bound).

package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// newOwnerRelink is CRM's owner relink over pool, built as the worker builds it (lane OW).
func newOwnerRelink(pool *pgxpool.Pool) *crmsubscribers.OwnerRelinkSubscriber {
	tx := pg.NewTransactor(pool)
	dir := bridges.NewOwnerDirectory(tx)
	return crmsubscribers.NewOwnerRelinkSubscriber(crmcommand.NewClaimOwnersHandler(tx, crmadapters.NewCrmLeadRepository(pool, tx),
		dir, crmadapters.NewAssignmentHistoryRepository(pool, tx), time.Now,
		func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }, ids.NewV7).WithPersons(dir))
}

// ownedCustomer is a complete customer row naming its owner by mobile and email ("" for none).
func ownedCustomer(key, phone, ownerMobile, ownerEmail string) crmcommand.ImportCustomerRow {
	return crmcommand.ImportCustomerRow{Key: key, Name: "Owned " + key, Phone: phone, Pincode: "302001", AddressLine1: "Shop 4", State: "Rajasthan",
		OwnerMobile: ownerMobile, OwnerEmail: ownerEmail}
}

// importCustomers sends rows as a dry run, then commits them under the dry run's import id; it answers
// both runs' results.
func (r *conformanceRig) importCustomers(t *testing.T, rows ...crmcommand.ImportCustomerRow) (dry, committed []bulkimport.Landed) {
	t.Helper()
	res := r.f.doWithHeaders(t, http.MethodPost, customersBulkURL, r.owner.AccessToken,
		bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{DryRun: true, FileName: "customers.xlsx", LastChunk: true, Rows: rows},
		map[string]string{"X-Forwarded-For": "198.51.100.41"})
	r.f.wantStatus(t, "the customers dry run", res, http.StatusOK)
	answer := decodeInto[landedAnswer](t, res.body)
	committed = r.post(t, customersBulkURL, bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{
		ImportID: answer.ImportID, FileName: "customers.xlsx", LastChunk: true, Rows: rows})
	return answer.Results, committed
}

// lead is the customer as the admin reads it.
func (r *conformanceRig) lead(t *testing.T, id string) crmports.LeadDto {
	t.Helper()
	res := r.f.do(t, http.MethodGet, "/api/v1/crm/leads/"+id, r.owner.AccessToken, nil)
	r.f.wantStatus(t, "read the customer", res, http.StatusOK)
	return decodeInto[crmports.LeadDto](t, res.body)
}

// waitOwner waits until the customer is assigned to member and no longer misses its owner.
func (r *conformanceRig) waitOwner(t *testing.T, id, member string) {
	t.Helper()
	waitFor(t, "the customer assigned to "+member, func() bool {
		l := r.lead(t, id)
		return l.AssigneeMembershipID == member && !slices.Contains(completeness.Fields(l.MissingFields), crmlead.FieldOwner)
	})
}

// addMember adds a member with mobile ("" for none) through POST /users and answers its membership id.
func (r *conformanceRig) addMember(t *testing.T, prefix, mobile string) (string, httpResp) {
	t.Helper()
	gen := r.f.gen(t)
	res := r.f.authedJSON(t, http.MethodPost, "/api/v1/users", r.owner.AccessToken, ports.CreateUserRequest{
		// The first name carries the label (and the fixture token): a test that searches the
		// member picker by name needs a substring it knows is there.
		Email: gen.Email(prefix), Password: gen.Password(), FirstName: gen.Label(prefix), LastName: gen.LastName(), Mobile: mobile})
	if res.status != http.StatusCreated {
		return "", res
	}
	return decodeInto[ports.CreateUserResponse](t, res.body).MembershipID, res
}

func (r *conformanceRig) mustAddMember(t *testing.T, prefix, mobile string) string {
	t.Helper()
	id, res := r.addMember(t, prefix, mobile)
	if id == "" {
		t.Fatalf("add %s: %d %s", prefix, res.status, res.body)
	}
	return id
}

// setMobile gives the member mobile through the profile update.
func (r *conformanceRig) setMobile(t *testing.T, member, mobile string) httpResp {
	t.Helper()
	return r.f.authedJSON(t, http.MethodPatch, "/api/v1/users/"+member+"/profile", r.owner.AccessToken,
		map[string]any{"designation": "", "department": "", "status_message": "", "mobile": mobile})
}

func wantNote(t *testing.T, what string, l bulkimport.Landed, field, code, original string) {
	t.Helper()
	if !slices.ContainsFunc(l.Notes, func(n completeness.Note) bool {
		return n.Field == field && n.Code == code && n.Original == original
	}) {
		t.Fatalf("%s: notes %+v, want %s on %s quoting %q", what, l.Notes, code, field, original)
	}
}

// Brief test 1: a member holds the mobile, so the commit assigns the customer and the dry run says so.
func TestE2E_OwnerImport_AMemberHoldingTheMobileOwnsTheCustomerOnCommit(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	member := r.mustAddMember(t, "holder", "9829011111")

	dry, res := r.importCustomers(t, ownedCustomer("C1", "9876511111", "98290 11111", ""))
	for what, l := range map[string]bulkimport.Landed{"dry run": dry[0], "commit": res[0]} {
		if l.State != bulkimport.StateCreated || l.AssigneeMembershipID != member || len(l.Notes) != 0 {
			t.Fatalf("%s: %+v, want created and owned by %s, no note", what, l, member)
		}
	}
	if l := r.lead(t, res[0].ID); l.AssigneeMembershipID != member || len(l.MissingFields) != 0 {
		t.Fatalf("the customer: assignee %q, missing %+v", l.AssigneeMembershipID, l.MissingFields)
	}
	h := r.f.do(t, http.MethodGet, "/api/v1/crm/leads/"+res[0].ID+"/assignments", r.owner.AccessToken, nil)
	r.f.wantStatus(t, "the assignment history", h, http.StatusOK)
	if !strings.Contains(string(h.body), crmlead.ReasonImportOwner) {
		t.Fatalf("history %s, want the reason %q", h.body, crmlead.ReasonImportOwner)
	}
}

// Brief test 2: nobody holds the mobile, so the customer lands unowned, noted and missing its owner;
// giving a member that mobile (the profile update) assigns it.
func TestE2E_OwnerImport_ACustomerWaitsForTheMemberGivenTheMobile(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	dry, res := r.importCustomers(t, ownedCustomer("C1", "9876522222", "9829022222", ""))
	for what, l := range map[string]bulkimport.Landed{"dry run": dry[0], "commit": res[0]} {
		if l.State != bulkimport.StateIncomplete || l.AssigneeMembershipID != "" || !slices.Equal(completeness.Fields(l.MissingFields), []string{crmlead.FieldOwner}) {
			t.Fatalf("%s: %+v, want incomplete, unowned, missing owner", what, l)
		}
		wantNote(t, what, l, "owner_mobile", crmcommand.NoteNoMember, "****2222")
	}

	member := r.mustAddMember(t, "later", "")
	if l := r.lead(t, res[0].ID); l.AssigneeMembershipID != "" {
		t.Fatalf("a member without the mobile was given the customer: %+v", l)
	}
	r.f.wantStatus(t, "give the member the mobile", r.setMobile(t, member, "9829022222"), http.StatusOK)
	r.waitOwner(t, res[0].ID, member)
}

// Brief test 3, the other order of arrival: the customer names its owner by email and mobile, nobody holds
// either; the team import brings the member, and the customer is theirs.
func TestE2E_OwnerImport_ACustomerWaitsForTheTeamImport(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	email := "rep-" + ids.NewV7().String()[28:] + "@owner.test"
	_, res := r.importCustomers(t, ownedCustomer("C1", "9876533333", "", strings.ToUpper(email)))
	wantNote(t, "commit", res[0], "owner_email", crmcommand.NoteNoMember, "r***@owner.test")

	c := bulkClient{f: r.f, token: r.owner.AccessToken, headers: map[string]string{"X-Forwarded-For": "198.51.100.42"},
		roleID: r.f.roleIDByName(t, r.owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)}
	row := c.row(email)
	row.Mobile = "9829033333"
	team := c.commit(t, uuid.New(), row)
	r.f.wantStatus(t, "the team import", team, http.StatusOK)
	results := wantResults(t, team, 1)
	if !results[0].OK {
		t.Fatalf("team row: %+v", results[0])
	}
	r.waitOwner(t, res[0].ID, results[0].ID)
}

// The race the chunk event closes: the member arrived while the chunk ran (the chunk read the team before
// the member joined, and the member's own event found nothing waiting yet). The chunk's customers_imported
// claims the customer once it commits. The rig runs the relink on the chunk event only, so no member event can be what claims it.
func TestE2E_OwnerImport_AMemberWhoJoinedMidChunkClaimsTheCustomer(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{ownerChunksOnly: true})
	member := r.mustAddMember(t, "midchunk", "9829044444")
	tx := pg.NewTransactor(r.importPool)
	leads := crmadapters.NewCrmLeadRepository(r.importPool, tx)
	stale := crmcommand.NewImportCustomersHandler(tx, leads, leads, bridges.NewHeldRows(tx), crmadapters.NewOutboxEnqueuer(), time.Now,
		func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }, ids.NewV7).
		WithOwners(staleDirectory{}, crmadapters.NewAssignmentHistoryRepository(r.importPool, tx), func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })
	out, err := stale.Handle(t.Context(), crmcommand.ImportCustomersCommand{
		TenantID: tenant.ID(r.owner.TenantID), Actor: bulkimport.Actor{MembershipID: uuid.MustParse(r.owner.MembershipID)}, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{ImportID: uuid.New(), FileName: "customers.xlsx", LastChunk: true,
			Rows: []crmcommand.ImportCustomerRow{ownedCustomer("C1", "9876544444", "9829044444", "")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if l := out.Rows[0]; l.State != bulkimport.StateIncomplete || l.AssigneeMembershipID != "" {
		t.Fatalf("the chunk that read the team before the member: %+v", l)
	}
	r.waitOwner(t, out.Rows[0].ID, member)
}

// staleDirectory is the team as a chunk read it before its members joined: nobody holds a key.
type staleDirectory struct{}

func (staleDirectory) MembersByOwnerKeys(context.Context, tenant.ID, crmlead.OwnerKeySet) (crmcommand.OwnerMatches, error) {
	return crmcommand.OwnerMatches{}, nil
}

func (staleDirectory) OwnerKeysOf(context.Context, tenant.ID, []string) (map[string]crmlead.OwnerKeys, error) {
	return map[string]crmlead.OwnerKeys{}, nil
}

// Brief test 4: a member who left keeps the number but matches nothing; the number is free for a current
// member, who then gets the customer.
func TestE2E_OwnerImport_ALeaverMatchesNothing(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	leaver := r.mustAddMember(t, "leaver", "9829055555")
	r.f.wantStatus(t, "the member leaves", r.f.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver+"/departures", r.owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "resigned"}), http.StatusOK)

	_, res := r.importCustomers(t, ownedCustomer("C1", "9876555555", "9829055555", ""))
	if l := res[0]; l.State != bulkimport.StateIncomplete || l.AssigneeMembershipID != "" {
		t.Fatalf("a leaver's mobile: %+v, want an unowned customer", l)
	}
	wantNote(t, "commit", res[0], "owner_mobile", crmcommand.NoteNoMember, "****5555")

	successor := r.mustAddMember(t, "successor", "9829055555")
	r.waitOwner(t, res[0].ID, successor)
}

// Lane OW round 1 (ruling 1, review I-1/I-2): only an admin-set number names an owner. A member who sets
// their own mobile keeps it and is given nothing; the admin re-saving that same number endorses it, and the
// member gets the customers waiting on it. Each "nothing happened" is asserted after a barrier: the relink
// has consumed the member's profile update, then the chunk of a customer imported after it (the import's own
// match and its chunk claim), round 2, review N-2.
func TestE2E_OwnerImport_AMembersOwnMobileClaimsNothingUntilAnAdminSavesIt(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	_, res := r.importCustomers(t, ownedCustomer("C1", "9876566666", "9829066666", ""))
	m := r.f.createMember(t, r.owner, "selfset")
	own := r.f.authedJSON(t, http.MethodPatch, "/api/v1/users/"+m.membershipID+"/profile", r.f.loginToken(t, m.email, m.password),
		map[string]any{"designation": "", "department": "", "status_message": "", "mobile": "9829066666"})
	r.f.wantStatus(t, "the member sets their own mobile", own, http.StatusOK)
	if got := decodeInto[ports.UserDto](t, own.body).Mobile; got != "+919829066666" {
		t.Fatalf("the member's own number: %q, want kept", got)
	}
	r.waitRelinked(t, "the relink to consume the member's own mobile", ownerRelinkKey("profile", m.membershipID))
	if l := r.lead(t, res[0].ID); l.AssigneeMembershipID != "" {
		t.Fatalf("the member's own number was given the customer: %+v", l)
	}
	_, later := r.importCustomers(t, ownedCustomer("C3", "9876566668", "9829066666", ""))
	if l := later[0]; l.AssigneeMembershipID != "" || l.State != bulkimport.StateIncomplete {
		t.Fatalf("an import naming the member's own number: %+v, want unowned", l)
	}
	wantNote(t, "an import naming the member's own number", later[0], "owner_mobile", crmcommand.NoteNoMember, "****6666")
	r.waitRelinked(t, "the relink to consume the chunk", ownerRelinkKey("customers", later[0].ID))
	if l := r.lead(t, later[0].ID); l.AssigneeMembershipID != "" {
		t.Fatalf("the chunk claim gave the member's own number the customer: %+v", l)
	}
	r.f.wantStatus(t, "the admin re-saves the number", r.setMobile(t, m.membershipID, "9829066666"), http.StatusOK)
	r.waitOwner(t, res[0].ID, m.membershipID)
	r.waitOwner(t, later[0].ID, m.membershipID)
}

// Lane OW round 1 (ruling 3): an admin changing a member's sign-in email gives them the customers waiting on
// the new address, as a member arriving with it would be.
func TestE2E_OwnerImport_AnAdminsEmailChangeClaims(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	addr := "readdressed-" + ids.NewV7().String()[28:] + "@owner.test"
	_, res := r.importCustomers(t, ownedCustomer("C1", "9876577777", "", addr))
	wantNote(t, "commit", res[0], "owner_email", crmcommand.NoteNoMember, "r***@owner.test")
	m := r.f.createMember(t, r.owner, "readdressed")
	r.f.wantStatus(t, "the admin changes the member's email", r.f.authedJSON(t, http.MethodPut, "/api/v1/users/"+m.membershipID+"/email",
		r.owner.AccessToken, ports.ChangeUserEmailRequest{Email: addr}), http.StatusOK)
	r.waitOwner(t, res[0].ID, m.membershipID)
}

// Brief test 5: a mobile is one current member's: a second member is refused 409 mobile_taken, whether
// added, updated or imported with it.
func TestE2E_Member_ADuplicateMobileIs409(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	r.mustAddMember(t, "first", "9829066666")

	_, dup := r.addMember(t, "second", "+91 98290 66666")
	if dup.status != http.StatusConflict || errCodeOf(dup) != ports.ErrCodeMobileTaken {
		t.Fatalf("a second member added with the mobile: %d %s", dup.status, dup.body)
	}
	other := r.mustAddMember(t, "other", "")
	if res := r.setMobile(t, other, "9829066666"); res.status != http.StatusConflict || errCodeOf(res) != ports.ErrCodeMobileTaken {
		t.Fatalf("a member given the mobile: %d %s", res.status, res.body)
	}
	c := bulkClient{f: r.f, token: r.owner.AccessToken, headers: map[string]string{"X-Forwarded-For": "198.51.100.43"},
		roleID: r.f.roleIDByName(t, r.owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)}
	row := c.row("dup-" + ids.NewV7().String()[28:] + "@owner.test")
	row.Mobile = "9829066666"
	team := c.dry(t, uuid.New(), row)
	r.f.wantStatus(t, "the team dry run", team, http.StatusOK)
	if got := wantResults(t, team, 1)[0]; got.OK || !slices.Contains(got.Errors["mobile"], identitycommand.ImportCodeMobileTaken) {
		t.Fatalf("an imported member with the mobile: %+v", got)
	}
}

// Brief test 6: the member picker never answers a phone; the team manager's own read does.
func TestE2E_Member_ThePickerNeverShowsAPhone(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	member := r.mustAddMember(t, "pickme", "9829077777")

	pick := r.f.do(t, http.MethodGet, "/api/v1/users/search?q=pickme", r.owner.AccessToken, nil)
	r.f.wantStatus(t, "the picker", pick, http.StatusOK)
	if !strings.Contains(string(pick.body), member) {
		t.Fatalf("the picker did not find the member: %s", pick.body)
	}
	if body := string(pick.body); strings.Contains(body, "9829077777") || strings.Contains(body, "mobile") || strings.Contains(body, "phone") {
		t.Fatalf("the picker answers a phone: %s", body)
	}
	read := r.f.do(t, http.MethodGet, "/api/v1/users/"+member, r.owner.AccessToken, nil)
	r.f.wantStatus(t, "the admin reads the member", read, http.StatusOK)
	if got := decodeInto[ports.UserDto](t, read.body).Mobile; got != "+919829077777" {
		t.Fatalf("the admin's read of the member: mobile %q", got)
	}
}

// ownerRelinkHandlers are the relink's handlers as the worker registers them, or its chunk handler only. Each
// message a handler consumed without error is recorded in consumed by [ownerRelinkKey], the barrier a test
// waits on before it asserts that a claim did not happen.
func ownerRelinkHandlers(sub *crmsubscribers.OwnerRelinkSubscriber, chunksOnly bool, consumed *sync.Map) []cqrs.EventHandler {
	hs := crmsubscribers.OwnerRelinkHandlers(sub)
	if chunksOnly {
		hs = []cqrs.EventHandler{cqrs.NewEventHandler(crmsubscribers.HandlerOwnerRelinkCustomers, sub.HandleCustomersImported)}
	}
	safe := messaging.ReplaySafeHandlerNames(hs)
	for i, h := range hs {
		observed := cqrs.EventHandler(consumedHandler{EventHandler: h, consumed: consumed})
		if slices.Contains(safe, h.HandlerName()) {
			observed = messaging.ReplaySafe(observed)
		}
		hs[i] = observed
	}
	return hs
}

// consumedHandler records every message its handler consumed without error.
type consumedHandler struct {
	cqrs.EventHandler
	consumed *sync.Map
}

func (h consumedHandler) Handle(ctx context.Context, event any) error {
	if err := h.EventHandler.Handle(ctx, event); err != nil {
		return err
	}
	switch e := event.(type) {
	case *identityevents.MembershipProfileUpdatedV1:
		if !e.MobileChanged {
			break
		}
		h.consumed.Store(ownerRelinkKey("profile", e.MembershipID.String()), true)
	case *crmevents.CustomersImportedV1:
		for _, id := range e.LeadIDs {
			h.consumed.Store(ownerRelinkKey("customers", id.String()), true)
		}
	}
	return nil
}

// ownerRelinkKey names a consumed message: a member's profile update that changed their mobile, or the chunk
// that landed a customer.
func ownerRelinkKey(kind, id string) string { return kind + ":" + id }

// waitRelinked waits until the owner relink has consumed the message key names.
func (r *conformanceRig) waitRelinked(t *testing.T, what, key string) {
	t.Helper()
	waitFor(t, what, func() bool { _, ok := r.ownerRelinked.Load(key); return ok })
}
