package command_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
)

const (
	ownMobile = "+919829012345"
	ownEmail  = "rep@owner.test"
)

// owners is the company's members by the keys an import names an owner by: member id → keys.
type owners map[string]crmlead.OwnerKeys

func (o owners) MembersByOwnerKeys(_ context.Context, _ tenancy.ID, keys crmlead.OwnerKeySet) (command.OwnerMatches, error) {
	m := command.OwnerMatches{ByMobile: map[string]string{}, ByEmail: map[string]string{}}
	for member, k := range o {
		for _, mobile := range keys.Mobiles {
			if k.Mobile != "" && k.Mobile == mobile {
				m.ByMobile[mobile] = member
			}
		}
		for _, e := range keys.Emails {
			if k.Email != "" && k.Email == e {
				m.ByEmail[e] = member
			}
		}
	}
	return m, nil
}

func (o owners) OwnerKeysOf(_ context.Context, _ tenancy.ID, members []string) (map[string]crmlead.OwnerKeys, error) {
	out := map[string]crmlead.OwnerKeys{}
	for _, m := range members {
		if k, ok := o[m]; ok {
			out[m] = k
		}
	}
	return out, nil
}

type ownerRig struct {
	*importRig
	owners  owners
	history *assignmenthistorytest.FakeRepository
}

func newOwnerRig(o owners) *ownerRig {
	r := &ownerRig{importRig: newImportRig(), owners: o, history: assignmenthistorytest.NewFakeRepository()}
	r.h = r.h.WithOwners(o, r.history, newTestHistoryID)
	return r
}

func (r *ownerRig) dry(t *testing.T, rows ...command.ImportCustomerRow) bulkimport.LandingResult {
	t.Helper()
	res, err := r.h.Handle(t.Context(), command.ImportCustomersCommand{TenantID: importTenant, Actor: r.actor,
		Request: bulkimport.LandingRequest[command.ImportCustomerRow]{DryRun: true, ImportID: uuid.New(), FileName: "c.xlsx", LastChunk: true, Rows: rows}})
	require.NoError(t, err)
	return res
}

func fullCustomer(key string) command.ImportCustomerRow {
	return command.ImportCustomerRow{Key: key, Name: "Customer " + key, Phone: "987650000" + key[len(key)-1:], Pincode: "302001", AddressLine1: "Shop 4", State: "Rajasthan"}
}

func withOwner(r command.ImportCustomerRow, mobile, email string) command.ImportCustomerRow {
	r.OwnerMobile, r.OwnerEmail = mobile, email
	return r
}

// Lane OW: an import names a customer's owner by Owner mobile and/or Owner email. A current member with the
// email, else with the mobile, gets it (the email wins over a mobile naming another member, with a note); a
// key nobody holds yet is the customer's wait, with a masked note; a key that is none is a note. Never a
// hold: every row lands, and the dry run says the same as the commit.
func TestImportCustomers_OwnerFromTheWorkbook(t *testing.T) {
	t.Parallel()
	a, b := uuid.NewString(), uuid.NewString()
	rows := []command.ImportCustomerRow{
		withOwner(fullCustomer("C1"), "98290 12345", ""),
		withOwner(fullCustomer("C2"), "9829054321", ""),
		withOwner(fullCustomer("C3"), "12345", "not-an-address"),
		withOwner(fullCustomer("C4"), "9829012345", "REP@owner.test"),
		withOwner(fullCustomer("C5"), "", "new@owner.test"),
		fullCustomer("C6"),
	}
	r := newOwnerRig(owners{a: {Mobile: ownMobile}, b: {Email: ownEmail}})
	dry := r.dry(t, rows...)
	res := r.commit(t, uuid.New(), rows...)
	for _, got := range []bulkimport.LandingResult{dry, res} {
		require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateIncomplete, bulkimport.StateIncomplete,
			bulkimport.StateCreated, bulkimport.StateIncomplete, bulkimport.StateIncomplete}, states(got))
		assignees := make([]string, len(got.Rows))
		for i, l := range got.Rows {
			assignees[i] = l.AssigneeMembershipID
		}
		require.Equal(t, []string{a, "", "", b, "", ""}, assignees)
		require.Equal(t, []completeness.Note{{Field: "owner_mobile", Code: command.NoteNoMember, Original: "****4321"}}, got.Rows[1].Notes)
		require.Equal(t, []completeness.Note{{Field: "owner_mobile", Code: completeness.NoteInvalid, Original: "****2345"},
			{Field: "owner_email", Code: completeness.NoteInvalid, Original: "***"}}, got.Rows[2].Notes, "an invalid key is quoted masked too (review M+-2)")
		require.Equal(t, []completeness.Note{{Field: "owner_mobile", Code: command.NoteOwnerConflict, Original: "****2345"}}, got.Rows[3].Notes)
		require.Equal(t, []completeness.Note{{Field: "owner_email", Code: command.NoteNoMember, Original: "n***@owner.test"}}, got.Rows[4].Notes)
		require.Equal(t, []string{crmlead.FieldOwner}, completeness.Fields(got.Rows[5].MissingFields))
	}
	lead := func(i int) *crmlead.CrmLead { return r.leads.ByID[crmlead.ID(res.Rows[i].ID)] }
	require.Equal(t, a, lead(0).AssigneeMembershipID())
	require.Equal(t, crmlead.OwnerKeys{Mobile: "+919829054321"}, lead(1).PendingOwner())
	require.Equal(t, crmlead.OwnerKeys{}, lead(2).PendingOwner())
	require.Equal(t, crmlead.OwnerKeys{Email: "new@owner.test"}, lead(4).PendingOwner())
	require.Len(t, r.history.ByID, 2, "one history row per customer given to its owner")
	for _, e := range r.history.ByID {
		require.Equal(t, crmlead.ReasonImportOwner, e.Reason())
		require.Equal(t, r.actor.MembershipID.String(), e.AssignedByMembershipID())
	}
}

// Lane OW, the wait closed later: a member who arrives with the key a customer waits on gets it (by the
// importer, reason import, one batch), the key is cleared; a customer reassigned by hand meanwhile is left
// alone; the customers of a chunk that committed after the member arrived are claimed from their own event.
func TestClaimOwners(t *testing.T) {
	t.Parallel()
	a, hand := uuid.NewString(), uuid.NewString()
	dir := owners{}
	r := newOwnerRig(dir)
	res := r.commit(t, uuid.New(), withOwner(fullCustomer("C1"), "9829012345", ""), withOwner(fullCustomer("C2"), "", ownEmail),
		withOwner(fullCustomer("C3"), "9829012345", ""))
	id := func(i int) crmlead.ID { return crmlead.ID(res.Rows[i].ID) }
	require.NoError(t, r.leads.UpdateByID(t.Context(), importTenant, id(2), func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(hand, uuid.NewString(), "by hand", importAt)
	}))
	claim := command.NewClaimOwnersHandler(crmleadtest.InlineTenantUoW{}, r.leads, dir, r.history, func() time.Time { return importAt }, newTestHistoryID, uuid.New)

	out, err := claim.Handle(t.Context(), command.ClaimOwnersCommand{TenantID: importTenant, Members: []string{a}})
	require.NoError(t, err)
	require.Empty(t, out.Claimed, "a member without keys claims nothing")

	dir[a] = crmlead.OwnerKeys{Mobile: ownMobile, Email: ownEmail}
	out, err = claim.Handle(t.Context(), command.ClaimOwnersCommand{TenantID: importTenant, Members: []string{a}})
	require.NoError(t, err)
	require.ElementsMatch(t, []crmlead.ID{id(0), id(1)}, out.Claimed[a])
	for _, i := range []int{0, 1} {
		l := r.leads.ByID[id(i)]
		require.Equal(t, a, l.AssigneeMembershipID())
		require.Equal(t, crmlead.OwnerKeys{}, l.PendingOwner())
	}
	require.Equal(t, hand, r.leads.ByID[id(2)].AssigneeMembershipID(), "a hand assignment wins")
	require.Len(t, r.history.ByID, 2)

	again, err := claim.Handle(t.Context(), command.ClaimOwnersCommand{TenantID: importTenant, Members: []string{a}})
	require.NoError(t, err)
	require.Empty(t, again.Claimed, "a redelivery finds nothing waiting")

	// customer first: a chunk that read the directory before the member arrived lands waiting; its own
	// event claims it once the member is there.
	r.h = r.h.WithOwners(owners{}, r.history, newTestHistoryID)
	late := r.commit(t, uuid.New(), withOwner(fullCustomer("C9"), "", ownEmail))
	waitingID := crmlead.ID(late.Rows[0].ID)
	require.Equal(t, crmlead.OwnerKeys{Email: ownEmail}, r.leads.ByID[waitingID].PendingOwner())
	out, err = claim.ClaimWaiting(t.Context(), command.ClaimWaitingCommand{TenantID: importTenant, LeadIDs: []crmlead.ID{waitingID, id(0)}})
	require.NoError(t, err)
	require.Equal(t, map[string][]crmlead.ID{a: {waitingID}}, out.Claimed)
	require.Equal(t, a, r.leads.ByID[waitingID].AssigneeMembershipID())
}

// leftMeanwhile is a directory whose member left after the claim read their keys: they still hold them
// (OwnerKeysOf ran first), but the company's current members, read once the customers are locked, no
// longer include them.
type leftMeanwhile struct{ owners }

func (leftMeanwhile) MembersByOwnerKeys(context.Context, tenancy.ID, crmlead.OwnerKeySet) (command.OwnerMatches, error) {
	return command.OwnerMatches{ByMobile: map[string]string{}, ByEmail: map[string]string{}}, nil
}

// blindOnce is a directory that names nobody for the first batch it is asked about.
type blindOnce struct {
	owners
	asked bool
}

func (d *blindOnce) MembersByOwnerKeys(ctx context.Context, tenantID tenancy.ID, keys crmlead.OwnerKeySet) (command.OwnerMatches, error) {
	if !d.asked {
		d.asked = true
		return command.OwnerMatches{}, nil
	}
	return d.owners.MembersByOwnerKeys(ctx, tenantID, keys)
}

// A full batch of customers nobody can be given must not hide the ones waiting behind it.
func TestClaimOwners_CustomersBehindAnUnclaimableBatchAreStillClaimed(t *testing.T) {
	t.Parallel()
	a := uuid.NewString()
	r := newOwnerRig(owners{})
	rows := make([]command.ImportCustomerRow, 0, 501)
	for i := range 501 {
		row := withOwner(fullCustomer("M"+strconv.Itoa(i)), "", ownEmail)
		row.Phone = strconv.Itoa(9100000000 + i)
		rows = append(rows, row)
	}
	r.commit(t, uuid.New(), rows...)
	dir := &blindOnce{owners: owners{a: {Email: ownEmail}}}
	claim := command.NewClaimOwnersHandler(crmleadtest.InlineTenantUoW{}, r.leads, dir, r.history, func() time.Time { return importAt }, newTestHistoryID, uuid.New)

	out, err := claim.Handle(t.Context(), command.ClaimOwnersCommand{TenantID: importTenant, Members: []string{a}})
	require.NoError(t, err)
	require.Len(t, out.Claimed[a], 1)
}

// failingCommit runs the claim's transaction and then fails to commit it: everything the closure did is
// rolled back.
type failingCommit struct{}

func (failingCommit) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(ctx context.Context) error) error {
	if err := fn(ctx); err != nil {
		return err
	}
	return errors.New("commit failed")
}

// Lane OW round 1 (review M+-3, M-3): the owner of a waiting customer is the directory's answer for the keys
// the customer waits on, read once it is locked, whichever member's event asked: the email's holder wins
// over the mobile's even when the mobile's holder triggered the claim, and a member who left after their
// keys were read is given nothing (the customer keeps waiting).
func TestClaimOwners_TheDirectoryDecidesOnceTheCustomersAreLocked(t *testing.T) {
	t.Parallel()
	a, b, c := uuid.NewString(), uuid.NewString(), uuid.NewString()
	dir := owners{}
	r := newOwnerRig(dir)
	res := r.commit(t, uuid.New(), withOwner(fullCustomer("C1"), "9829012345", ownEmail), withOwner(fullCustomer("C2"), "9829012399", ""))
	both, leaverOnly := crmlead.ID(res.Rows[0].ID), crmlead.ID(res.Rows[1].ID)
	dir[a], dir[b] = crmlead.OwnerKeys{Mobile: ownMobile}, crmlead.OwnerKeys{Email: ownEmail}
	claim := command.NewClaimOwnersHandler(crmleadtest.InlineTenantUoW{}, r.leads, dir, r.history, func() time.Time { return importAt }, newTestHistoryID, uuid.New)

	out, err := claim.Handle(t.Context(), command.ClaimOwnersCommand{TenantID: importTenant, Members: []string{a}})
	require.NoError(t, err)
	require.Equal(t, map[string][]crmlead.ID{b: {both}}, out.Claimed, "the email wins, whoever's event asked")
	require.Equal(t, b, r.leads.ByID[both].AssigneeMembershipID())

	gone := leftMeanwhile{owners{c: {Mobile: "+919829012399"}}}
	claim = command.NewClaimOwnersHandler(crmleadtest.InlineTenantUoW{}, r.leads, gone, r.history, func() time.Time { return importAt }, newTestHistoryID, uuid.New)
	out, err = claim.Handle(t.Context(), command.ClaimOwnersCommand{TenantID: importTenant, Members: []string{c}})
	require.NoError(t, err)
	require.Empty(t, out.Claimed, "a leaver is given nothing")
	require.Empty(t, r.leads.ByID[leaverOnly].AssigneeMembershipID())
	require.Equal(t, crmlead.OwnerKeys{Mobile: "+919829012399"}, r.leads.ByID[leaverOnly].PendingOwner(), "the customer keeps waiting")
}

// Lane OW round 1 (review M+-1): a round whose transaction does not commit names nobody as given anything.
func TestClaimOwners_AFailedRoundClaimsNothing(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(command.ClaimOwnersHandler, string, crmlead.ID) (command.ClaimOwnersResult, error){
		"a member's keys": func(h command.ClaimOwnersHandler, member string, _ crmlead.ID) (command.ClaimOwnersResult, error) {
			return h.Handle(t.Context(), command.ClaimOwnersCommand{TenantID: importTenant, Members: []string{member}})
		},
		"a chunk's customers": func(h command.ClaimOwnersHandler, _ string, id crmlead.ID) (command.ClaimOwnersResult, error) {
			return h.ClaimWaiting(t.Context(), command.ClaimWaitingCommand{TenantID: importTenant, LeadIDs: []crmlead.ID{id}})
		},
	} {
		a := uuid.NewString()
		dir := owners{}
		r := newOwnerRig(dir)
		res := r.commit(t, uuid.New(), withOwner(fullCustomer("C1"), "9829012345", ""))
		dir[a] = crmlead.OwnerKeys{Mobile: ownMobile}
		claim := command.NewClaimOwnersHandler(failingCommit{}, r.leads, dir, r.history, func() time.Time { return importAt }, newTestHistoryID, uuid.New)
		out, err := run(claim, a, crmlead.ID(res.Rows[0].ID))
		require.Error(t, err, name)
		require.Empty(t, out.Claimed, name)
	}
}

// personMemberships is Identity's answer to a person's current memberships, by company.
type personMemberships map[string]map[tenancy.ID][]string

func (p personMemberships) CurrentMembershipsOf(_ context.Context, personID string) (map[tenancy.ID][]string, error) {
	return p[personID], nil
}

// Lane OW round 1 (ruling 3, review M-4): LeadKart staff changing a person's sign-in email re-addresses them in
// every company, so the customers waiting on the new address are claimed in each company the person is a
// current member of, by that membership.
func TestClaimOwners_ForAPersonInEveryCompany(t *testing.T) {
	t.Parallel()
	a, person := uuid.NewString(), uuid.NewString()
	dir := owners{}
	r := newOwnerRig(dir)
	res := r.commit(t, uuid.New(), withOwner(fullCustomer("C1"), "", ownEmail))
	dir[a] = crmlead.OwnerKeys{Email: ownEmail}
	persons := personMemberships{person: {importTenant: {a}}}
	claim := command.NewClaimOwnersHandler(crmleadtest.InlineTenantUoW{}, r.leads, dir, r.history, func() time.Time { return importAt }, newTestHistoryID, uuid.New).
		WithPersons(persons)

	out, err := claim.ClaimForPerson(t.Context(), command.ClaimForPersonCommand{PersonID: person})
	require.NoError(t, err)
	require.Equal(t, map[string][]crmlead.ID{a: {crmlead.ID(res.Rows[0].ID)}}, out.Claimed)

	out, err = claim.ClaimForPerson(t.Context(), command.ClaimForPersonCommand{PersonID: uuid.NewString()})
	require.NoError(t, err)
	require.Empty(t, out.Claimed, "a person in no company claims nothing")
}
