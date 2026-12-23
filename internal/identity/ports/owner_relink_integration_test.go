//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the rig stops its router with the test; waits are waitFor (15s bound).

package ports_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ownedCustomer is a complete customer row naming its owner by mobile and email ("" for none).
func ownedCustomer(key, phone, ownerMobile, ownerEmail string) crmcommand.ImportCustomerRow {
	return crmcommand.ImportCustomerRow{Key: key, Name: "Owned " + key, Phone: phone, Pincode: "302001", AddressLine1: "Shop 4", State: "Rajasthan",
		OwnerMobile: ownerMobile, OwnerEmail: ownerEmail}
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
func TestHTTP_OwnerImport_AMemberHoldingTheMobileOwnsTheCustomerOnCommit(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	member := r.MustAddMember(t, "holder", "9829011111")

	dry, res := r.ImportCustomers(t, ownedCustomer("C1", "9876511111", "98290 11111", ""))
	for what, l := range map[string]bulkimport.Landed{"dry run": dry[0], "commit": res[0]} {
		if l.State != bulkimport.StateCreated || l.AssigneeMembershipID != member || len(l.Notes) != 0 {
			t.Fatalf("%s: %+v, want created and owned by %s, no note", what, l, member)
		}
	}
	if l := r.Lead(t, res[0].ID); l.AssigneeMembershipID != member || len(l.MissingFields) != 0 {
		t.Fatalf("the customer: assignee %q, missing %+v", l.AssigneeMembershipID, l.MissingFields)
	}
	h := r.F.Do(t, http.MethodGet, "/api/v1/crm/leads/"+res[0].ID+"/assignments", r.Owner.AccessToken, nil)
	r.F.WantStatus(t, "the assignment history", h, http.StatusOK)
	if !strings.Contains(string(h.Body), crmlead.ReasonImportOwner) {
		t.Fatalf("history %s, want the reason %q", h.Body, crmlead.ReasonImportOwner)
	}
}

// Brief test 2: nobody holds the mobile, so the customer lands unowned, noted and missing its owner;
// giving a member that mobile (the profile update) assigns it.
func TestHTTP_OwnerImport_ACustomerWaitsForTheMemberGivenTheMobile(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	dry, res := r.ImportCustomers(t, ownedCustomer("C1", "9876522222", "9829022222", ""))
	for what, l := range map[string]bulkimport.Landed{"dry run": dry[0], "commit": res[0]} {
		if l.State != bulkimport.StateIncomplete || l.AssigneeMembershipID != "" || !slices.Equal(completeness.Fields(l.MissingFields), []string{crmlead.FieldOwner}) {
			t.Fatalf("%s: %+v, want incomplete, unowned, missing owner", what, l)
		}
		wantNote(t, what, l, "owner_mobile", crmcommand.NoteNoMember, "****2222")
	}

	member := r.MustAddMember(t, "later", "")
	if l := r.Lead(t, res[0].ID); l.AssigneeMembershipID != "" {
		t.Fatalf("a member without the mobile was given the customer: %+v", l)
	}
	r.F.WantStatus(t, "give the member the mobile", r.SetMobile(t, member, "9829022222"), http.StatusOK)
	r.WaitOwner(t, res[0].ID, member)
}

// Brief test 3, the other order of arrival: the customer names its owner by email and mobile, nobody holds
// either; the team import brings the member, and the customer is theirs.
func TestHTTP_OwnerImport_ACustomerWaitsForTheTeamImport(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	email := "rep-" + ids.NewV7().String()[28:] + "@owner.test"
	_, res := r.ImportCustomers(t, ownedCustomer("C1", "9876533333", "", strings.ToUpper(email)))
	wantNote(t, "commit", res[0], "owner_email", crmcommand.NoteNoMember, "r***@owner.test")

	c := hosttest.BulkClient{F: r.F, Token: r.Owner.AccessToken, Headers: map[string]string{"X-Forwarded-For": "198.51.100.42"},
		RoleID: r.F.RoleIDByName(t, r.Owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)}
	row := c.Row(email)
	row.Mobile = "9829033333"
	team := c.Commit(t, uuid.New(), row)
	r.F.WantStatus(t, "the team import", team, http.StatusOK)
	results := hosttest.WantResults(t, team, 1)
	if !results[0].OK {
		t.Fatalf("team row: %+v", results[0])
	}
	r.WaitOwner(t, res[0].ID, results[0].ID)
}

// The race the chunk event closes: the member arrived while the chunk ran (the chunk read the team before
// the member joined, and the member's own event found nothing waiting yet). The chunk's customers_imported
// claims the customer once it commits. The rig runs the relink on the chunk event only, so no member event can be what claims it.
func TestHTTP_OwnerImport_AMemberWhoJoinedMidChunkClaimsTheCustomer(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{OwnerChunksOnly: true})
	member := r.MustAddMember(t, "midchunk", "9829044444")
	tx := pg.NewTransactor(r.ImportPool)
	leads := crmadapters.NewCrmLeadRepository(r.ImportPool, tx)
	stale := crmcommand.NewImportCustomersHandler(tx, leads, leads, bridges.NewHeldRows(tx), crmadapters.NewOutboxEnqueuer(), time.Now,
		func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }, ids.NewV7).
		WithOwners(staleDirectory{}, crmadapters.NewAssignmentHistoryRepository(r.ImportPool, tx), func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })
	out, err := stale.Handle(t.Context(), crmcommand.ImportCustomersCommand{
		TenantID: tenancy.ID(r.Owner.TenantID), Actor: bulkimport.Actor{MembershipID: uuid.MustParse(r.Owner.MembershipID)}, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{ImportID: uuid.New(), FileName: "customers.xlsx", LastChunk: true,
			Rows: []crmcommand.ImportCustomerRow{ownedCustomer("C1", "9876544444", "9829044444", "")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if l := out.Rows[0]; l.State != bulkimport.StateIncomplete || l.AssigneeMembershipID != "" {
		t.Fatalf("the chunk that read the team before the member: %+v", l)
	}
	r.WaitOwner(t, out.Rows[0].ID, member)
}

// staleDirectory is the team as a chunk read it before its members joined: nobody holds a key.
type staleDirectory struct{}

func (staleDirectory) MembersByOwnerKeys(context.Context, tenancy.ID, crmlead.OwnerKeySet) (crmcommand.OwnerMatches, error) {
	return crmcommand.OwnerMatches{}, nil
}

func (staleDirectory) OwnerKeysOf(context.Context, tenancy.ID, []string) (map[string]crmlead.OwnerKeys, error) {
	return map[string]crmlead.OwnerKeys{}, nil
}

// Brief test 4: a member who left keeps the number but matches nothing; the number is free for a current
// member, who then gets the customer.
func TestHTTP_OwnerImport_ALeaverMatchesNothing(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	leaver := r.MustAddMember(t, "leaver", "9829055555")
	r.F.WantStatus(t, "the member leaves", r.F.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver+"/departures", r.Owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "resigned"}), http.StatusOK)

	_, res := r.ImportCustomers(t, ownedCustomer("C1", "9876555555", "9829055555", ""))
	if l := res[0]; l.State != bulkimport.StateIncomplete || l.AssigneeMembershipID != "" {
		t.Fatalf("a leaver's mobile: %+v, want an unowned customer", l)
	}
	wantNote(t, "commit", res[0], "owner_mobile", crmcommand.NoteNoMember, "****5555")

	successor := r.MustAddMember(t, "successor", "9829055555")
	r.WaitOwner(t, res[0].ID, successor)
}

// Lane OW round 1 (ruling 1, review I-1/I-2): only an admin-set number names an owner. A member who sets
// their own mobile keeps it and is given nothing; the admin re-saving that same number endorses it, and the
// member gets the customers waiting on it. Each "nothing happened" is asserted after a barrier: the relink
// has consumed the member's profile update, then the chunk of a customer imported after it (the import's own
// match and its chunk claim), round 2, review N-2.
func TestHTTP_OwnerImport_AMembersOwnMobileClaimsNothingUntilAnAdminSavesIt(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	_, res := r.ImportCustomers(t, ownedCustomer("C1", "9876566666", "9829066666", ""))
	m := r.F.CreateMember(t, r.Owner, "selfset")
	own := r.F.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+m.MembershipID+"/profile", r.F.LoginToken(t, m.Email, m.Password),
		map[string]any{"designation": "", "department": "", "status_message": "", "mobile": "9829066666"})
	r.F.WantStatus(t, "the member sets their own mobile", own, http.StatusOK)
	if got := hosttest.DecodeInto[ports.UserDto](t, own.Body).Mobile; got != "+919829066666" {
		t.Fatalf("the member's own number: %q, want kept", got)
	}
	r.WaitRelinked(t, "the relink to consume the member's own mobile", hosttest.OwnerRelinkKey("profile", m.MembershipID))
	if l := r.Lead(t, res[0].ID); l.AssigneeMembershipID != "" {
		t.Fatalf("the member's own number was given the customer: %+v", l)
	}
	_, later := r.ImportCustomers(t, ownedCustomer("C3", "9876566668", "9829066666", ""))
	if l := later[0]; l.AssigneeMembershipID != "" || l.State != bulkimport.StateIncomplete {
		t.Fatalf("an import naming the member's own number: %+v, want unowned", l)
	}
	wantNote(t, "an import naming the member's own number", later[0], "owner_mobile", crmcommand.NoteNoMember, "****6666")
	r.WaitRelinked(t, "the relink to consume the chunk", hosttest.OwnerRelinkKey("customers", later[0].ID))
	if l := r.Lead(t, later[0].ID); l.AssigneeMembershipID != "" {
		t.Fatalf("the chunk claim gave the member's own number the customer: %+v", l)
	}
	r.F.WantStatus(t, "the admin re-saves the number", r.SetMobile(t, m.MembershipID, "9829066666"), http.StatusOK)
	r.WaitOwner(t, res[0].ID, m.MembershipID)
	r.WaitOwner(t, later[0].ID, m.MembershipID)
}

// Lane OW round 1 (ruling 3): an admin changing a member's sign-in email gives them the customers waiting on
// the new address, as a member arriving with it would be.
func TestHTTP_OwnerImport_AnAdminsEmailChangeClaims(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	addr := "readdressed-" + ids.NewV7().String()[28:] + "@owner.test"
	_, res := r.ImportCustomers(t, ownedCustomer("C1", "9876577777", "", addr))
	wantNote(t, "commit", res[0], "owner_email", crmcommand.NoteNoMember, "r***@owner.test")
	m := r.F.CreateMember(t, r.Owner, "readdressed")
	r.F.WantStatus(t, "the admin changes the member's email", r.F.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+m.MembershipID+"/email",
		r.Owner.AccessToken, ports.ChangeUserEmailRequest{Email: addr}), http.StatusOK)
	r.WaitOwner(t, res[0].ID, m.MembershipID)
}

// Brief test 5: a mobile is one current member's: a second member is refused 409 mobile_taken, whether
// added, updated or imported with it.
func TestHTTP_Member_ADuplicateMobileIs409(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	r.MustAddMember(t, "first", "9829066666")

	_, dup := r.AddMember(t, "second", "+91 98290 66666")
	if dup.Status != http.StatusConflict || hosttest.ErrCodeOf(dup) != ports.ErrCodeMobileTaken {
		t.Fatalf("a second member added with the mobile: %d %s", dup.Status, dup.Body)
	}
	other := r.MustAddMember(t, "other", "")
	if res := r.SetMobile(t, other, "9829066666"); res.Status != http.StatusConflict || hosttest.ErrCodeOf(res) != ports.ErrCodeMobileTaken {
		t.Fatalf("a member given the mobile: %d %s", res.Status, res.Body)
	}
	c := hosttest.BulkClient{F: r.F, Token: r.Owner.AccessToken, Headers: map[string]string{"X-Forwarded-For": "198.51.100.43"},
		RoleID: r.F.RoleIDByName(t, r.Owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)}
	row := c.Row("dup-" + ids.NewV7().String()[28:] + "@owner.test")
	row.Mobile = "9829066666"
	team := c.Dry(t, uuid.New(), row)
	r.F.WantStatus(t, "the team dry run", team, http.StatusOK)
	if got := hosttest.WantResults(t, team, 1)[0]; got.OK || !slices.Contains(got.Errors["mobile"], identitycommand.ImportCodeMobileTaken) {
		t.Fatalf("an imported member with the mobile: %+v", got)
	}
}

// Brief test 6: the member picker never answers a phone; the team manager's own read does.
func TestHTTP_Member_ThePickerNeverShowsAPhone(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	member := r.MustAddMember(t, "pickme", "9829077777")

	pick := r.F.Do(t, http.MethodGet, "/api/v1/users/search?q=pickme", r.Owner.AccessToken, nil)
	r.F.WantStatus(t, "the picker", pick, http.StatusOK)
	if !strings.Contains(string(pick.Body), member) {
		t.Fatalf("the picker did not find the member: %s", pick.Body)
	}
	if body := string(pick.Body); strings.Contains(body, "9829077777") || strings.Contains(body, "mobile") || strings.Contains(body, "phone") {
		t.Fatalf("the picker answers a phone: %s", body)
	}
	read := r.F.Do(t, http.MethodGet, "/api/v1/users/"+member, r.Owner.AccessToken, nil)
	r.F.WantStatus(t, "the admin reads the member", read, http.StatusOK)
	if got := hosttest.DecodeInto[ports.UserDto](t, read.Body).Mobile; got != "+919829077777" {
		t.Fatalf("the admin's read of the member: mobile %q", got)
	}
}
