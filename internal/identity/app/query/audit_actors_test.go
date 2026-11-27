package query_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// fakeActors is a [query.ActorDirectory] over fixed people; it records every ask, so a test can
// prove a page costs one lookup and that a hidden operator is never asked about.
type fakeActors struct {
	members  map[person.ID]query.ActorRef // by person, in the one company
	names    map[person.ID]string
	inTenant [][]person.ID
	byName   [][]person.ID
	err      error
}

func (f *fakeActors) InTenant(_ context.Context, _ tenant.ID, ids []person.ID) ([]query.ActorRef, error) {
	f.inTenant = append(f.inTenant, ids)
	var out []query.ActorRef
	for _, id := range ids {
		if a, ok := f.members[id]; ok {
			out = append(out, a)
		}
	}
	return out, f.err
}

func (f *fakeActors) Persons(_ context.Context, ids []person.ID) ([]query.ActorRef, error) {
	f.byName = append(f.byName, ids)
	var out []query.ActorRef
	for _, id := range ids {
		if n, ok := f.names[id]; ok {
			out = append(out, query.ActorRef{PersonID: id, Name: n})
		}
	}
	return out, f.err
}

// C4-2: the company feed names who did it, in one lookup for the page, a leaver included; an
// impersonated row shows neither the operator's id nor their name.
func TestListAuditEventsByTenant_NamesTheActorsInOneLookup(t *testing.T) {
	t.Parallel()
	ann, bob, operator := uuid.New(), uuid.New(), uuid.New()
	annM, bobM := uuid.New(), uuid.New()
	reader := &fakeAuditReader{tenantEntries: []audit.Entry{
		{ID: uuid.New(), Action: "a", UserID: ann, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "b", UserID: ann, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "c", UserID: bob, OccurredAtUTC: auditAt}, // bob has left: still named
		{ID: uuid.New(), Action: "d", UserID: operator, ActOperatorID: operator, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "e", OccurredAtUTC: auditAt}, // a system event: no actor
	}}
	actors := &fakeActors{members: map[person.ID]query.ActorRef{
		person.ID(ann.String()): {PersonID: person.ID(ann.String()), MembershipID: membership.ID(annM.String()), Name: "Ann Rao"},
		person.ID(bob.String()): {PersonID: person.ID(bob.String()), MembershipID: membership.ID(bobM.String()), Name: "Bob Iyer"},
	}}
	page, err := query.NewListAuditEventsByTenantHandler(reader, query.WithActors(actors)).
		Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tenant.ID(auditTenantUUID)})
	if err != nil {
		t.Fatal(err)
	}
	if len(actors.inTenant) != 1 || len(actors.inTenant[0]) != 2 {
		t.Fatalf("lookups = %v, want one lookup of the two distinct people (not the operator, not a system row)", actors.inTenant)
	}
	got := page.Items
	if got[0].ActorMembershipID != annM.String() || got[0].ActorName != "Ann Rao" || got[1].ActorName != "Ann Rao" {
		t.Errorf("ann's rows = %+v / %+v", got[0], got[1])
	}
	if got[2].ActorMembershipID != bobM.String() || got[2].ActorName != "Bob Iyer" {
		t.Errorf("bob's row = %+v", got[2])
	}
	for _, v := range []query.AuditEventView{got[3], got[4]} {
		if v.ActorID != "" || v.ActorMembershipID != "" || v.ActorName != "" {
			t.Errorf("a support or system row names nobody: %+v", v)
		}
	}
}

func TestListAuditEventsByTenant_ADirectoryFailureIsReturned(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	reader := &fakeAuditReader{tenantEntries: []audit.Entry{{ID: uuid.New(), Action: "a", UserID: uuid.New(), OccurredAtUTC: auditAt}}}
	_, err := query.NewListAuditEventsByTenantHandler(reader, query.WithActors(&fakeActors{err: boom})).
		Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tenant.ID(auditTenantUUID)})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the directory failure", err)
	}
}

// The caller's own feed: the actor is the caller, named once; the membership id is the caller's
// own, and only on events of the company they are in now.
func TestListAuditEventsByUser_NamesTheCallerAndTheirMembershipHere(t *testing.T) {
	t.Parallel()
	me, here, elsewhere := uuid.New(), uuid.MustParse(auditTenantUUID), uuid.New()
	reader := &fakeAuditReader{userEntries: []audit.Entry{
		{ID: uuid.New(), Action: "a", UserID: me, TenantID: here, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "b", UserID: me, TenantID: elsewhere, OccurredAtUTC: auditAt},
	}}
	actors := &fakeActors{names: map[person.ID]string{person.ID(me.String()): "Me Myself"}}
	page, err := query.NewListAuditEventsByUserHandler(reader, query.WithActors(actors)).Handle(t.Context(), query.ListAuditEventsByUserQuery{
		UserID: person.ID(me.String()), CallerTenantID: tenant.ID(auditTenantUUID), CallerMembershipID: "0190a000-0000-7000-8000-0000000000a1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(actors.byName) != 1 || page.Items[0].ActorName != "Me Myself" || page.Items[1].ActorName != "Me Myself" {
		t.Fatalf("lookups %v, items %+v", actors.byName, page.Items)
	}
	if page.Items[0].ActorMembershipID == "" || page.Items[1].ActorMembershipID != "" {
		t.Errorf("membership ids = %q / %q, want the caller's only on this company's event", page.Items[0].ActorMembershipID, page.Items[1].ActorMembershipID)
	}
}

// The platform trail names the staff member; one lookup for the page.
func TestListPlatformAccess_NamesTheOperatorsInOneLookup(t *testing.T) {
	t.Parallel()
	op1, op2 := uuid.New(), uuid.New()
	reader := &fakeAuditReader{accessEntries: []audit.Entry{
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, UserID: op1, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeWrite, UserID: op1, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, UserID: op2, OccurredAtUTC: auditAt},
	}}
	actors := &fakeActors{names: map[person.ID]string{person.ID(op1.String()): "Staff One"}} // op2 has no name on file
	page, err := query.NewListPlatformAccessHandler(reader, query.WithActors(actors)).Handle(t.Context(), query.ListPlatformAccessQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(actors.byName) != 1 || len(actors.byName[0]) != 2 {
		t.Fatalf("lookups = %v, want one lookup of the two operators", actors.byName)
	}
	if page.Items[0].OperatorName != "Staff One" || page.Items[1].OperatorName != "Staff One" || page.Items[2].OperatorName != "" {
		t.Errorf("operator names = %q %q %q", page.Items[0].OperatorName, page.Items[1].OperatorName, page.Items[2].OperatorName)
	}
}
