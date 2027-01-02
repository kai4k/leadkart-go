package command_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/stretchr/testify/require"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// otherTenant is a second company for people who belong elsewhere.
const otherTenant = tenancy.ID("44444444-4444-4444-4444-444444444444")

var (
	importID = uuid.MustParse("0190c000-0000-7000-8000-000000000001")
	chunkID  = uuid.MustParse("0190c000-0000-7000-8000-000000000002")
	// runCommandID is the X-Command-Id of every chunk importWorld.run sends.
	runCommandID = uuid.MustParse("0190c000-0000-7000-8000-000000000003")
)

// importPersons is the person store of the import tests: the fake repository, the acting members
// synthesised (createUserPersons), and a count of every read and the emails of every AddMany.
type importPersons struct {
	createUserPersons
	reads *int
	added *[][]string
}

func (p importPersons) GetManyByEmail(ctx context.Context, es []email.Address) ([]*person.Person, error) {
	*p.reads++
	return p.FakeRepository.GetManyByEmail(ctx, es)
}

func (p importPersons) GetByID(ctx context.Context, id person.ID) (*person.Person, error) {
	*p.reads++
	return p.createUserPersons.GetByID(ctx, id)
}

func (p importPersons) GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	*p.reads++
	return p.createUserPersons.GetByIDs(ctx, ids)
}

func (p importPersons) AddMany(ctx context.Context, ps []*person.Person) error {
	addrs := make([]string, 0, len(ps))
	for _, x := range ps {
		addrs = append(addrs, x.Email().String())
	}
	*p.added = append(*p.added, addrs)
	return p.FakeRepository.AddMany(ctx, ps)
}

// conflictingMembers answers AddMany with the unique violation a concurrent add causes.
type conflictingMembers struct{ membership.Repository }

func (conflictingMembers) AddMany(context.Context, tenancy.ID, []*membership.Membership) error {
	return membership.ErrAlreadyMember
}

// numberedUoW numbers its units of work; the events fake records which one each event was
// enqueued in.
type numberedUoW struct{ n *int }

type uowKey struct{}

func (u numberedUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	*u.n++
	return fn(context.WithValue(ctx, uowKey{}, *u.n))
}

type enqueued struct {
	uow   int
	event integrationevents.Event
}

type recordingEvents struct{ got *[]enqueued }

func (r recordingEvents) EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error {
	n, _ := ctx.Value(uowKey{}).(int)
	for _, e := range events {
		*r.got = append(*r.got, enqueued{uow: n, event: e})
	}
	return nil
}

type importWorld struct {
	*authzWorld
	persons     *persontest.FakeRepository
	memberships membership.Repository
	uows        int
	events      []enqueued
	reads       int
	added       [][]string
	nextID      int
}

func newImportWorld(t *testing.T) *importWorld {
	t.Helper()
	w := &importWorld{authzWorld: newAuthzWorld(t), persons: persontest.NewFakeRepository(), nextID: 1000}
	w.memberships = w.members
	return w
}

func (w *importWorld) handler() command.ImportMembersHandler {
	persons := importPersons{createUserPersons: createUserPersons{w.persons}, reads: &w.reads, added: &w.added}
	newPersonID := func() person.ID { w.nextID++; return person.ID(awID(w.nextID)) }
	newMembershipID := func() memberid.ID { w.nextID++; return memberid.ID(awID(w.nextID)) }
	return command.NewImportMembersHandler(numberedUoW{&w.uows}, persons, w.memberships, w.roles, w.history, w.lock,
		recordingEvents{&w.events}, awClock, newPersonID, newMembershipID, func() uuid.UUID { return chunkID })
}

func (w *importWorld) run(t *testing.T, actor authority.Actor, dryRun bool, rows ...command.ImportMemberRow) ([]bulkimport.RowResult, error) {
	t.Helper()
	res, err := w.handler().Handle(t.Context(), command.ImportMembersCommand{
		TenantID: awTenant, Actor: actor, CommandID: runCommandID,
		Request: bulkimport.Request[command.ImportMemberRow]{DryRun: dryRun, ImportID: importID, FileName: "team.xlsx", LastChunk: true, Rows: rows},
	})
	return res.Results, err
}

// seedPerson stores a person (a credential is a membership's login's, ADR 0079 amendment).
func (w *importWorld) seedPerson(t *testing.T, id person.ID, addr, first, last string) *person.Person {
	t.Helper()
	p, err := person.New(id, mustEmail(t, addr), first, last, testNow)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	p.PullEvents()
	if err := w.persons.Add(t.Context(), p); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	return p
}

// withEmail gives the member's person the address: a stored person and the email the membership
// store joins on.
func (w *importWorld) withEmail(t *testing.T, m *membership.Membership, addr string) *membership.Membership {
	t.Helper()
	w.seedPerson(t, m.PersonID(), addr, "Known", "Member")
	w.members.RecordEmail(m.PersonID(), mustEmail(t, addr))
	return m
}

// membershipElsewhere stores a membership of p in another company.
func (w *importWorld) membershipElsewhere(t *testing.T, p *person.Person, status membership.Status) {
	t.Helper()
	w.next++
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(w.next)), PersonID: p.ID(), TenantID: otherTenant, Status: status, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), m); err != nil {
		t.Fatalf("add membership elsewhere: %v", err)
	}
}

func mustEmail(t *testing.T, raw string) email.Address {
	t.Helper()
	a, err := email.New(raw)
	if err != nil {
		t.Fatalf("email.New(%q): %v", raw, err)
	}
	return a
}

func importRow(addr string, roles ...*role.Role) command.ImportMemberRow {
	ids := make([]string, 0, len(roles))
	for _, r := range roles {
		ids = append(ids, r.ID().String())
	}
	return command.ImportMemberRow{FirstName: "Asha", LastName: "Rao", Email: addr, RoleIDs: ids}
}

func reportingTo(r command.ImportMemberRow, manager string) command.ImportMemberRow {
	r.ManagerEmail = manager
	return r
}

// errorsOf is every failed row's errors by index, for one comparison.
func errorsOf(results []bulkimport.RowResult) map[int]map[string][]string {
	out := map[int]map[string][]string{}
	for _, r := range results {
		if !r.OK {
			out[r.Index] = r.Errors
		}
	}
	return out
}

func requireAllOK(t *testing.T, results []bulkimport.RowResult, n int) {
	t.Helper()
	if len(results) != n {
		t.Fatalf("results = %d, want %d", len(results), n)
	}
	if bad := errorsOf(results); len(bad) != 0 {
		t.Fatalf("failed rows: %v", bad)
	}
}

func (w *importWorld) membersOfImport(t *testing.T) []*membership.Membership {
	t.Helper()
	all, err := w.members.ListForTenant(t.Context(), awTenant)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	return slices.DeleteFunc(all, func(m *membership.Membership) bool { return m.ImportID() == "" })
}

func (w *importWorld) eventsOf(topic string) []enqueued {
	var out []enqueued
	for _, e := range w.events {
		if e.event.Topic() == topic {
			out = append(out, e)
		}
	}
	return out
}

func TestImportMembers_DryRunWritesNothing(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	results, err := w.run(t, w.adminActor(t), true,
		importRow("one@import.test", w.exec), importRow("two@import.test", w.exec), importRow("three@import.test", w.teamLead))
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	requireAllOK(t, results, 3)
	for _, r := range results {
		if r.ID != "" || len(r.Warnings) != 0 {
			t.Errorf("row %d: id %q warnings %v, want none on a dry run", r.Index, r.ID, r.Warnings)
		}
	}
	for _, addr := range []string{"one@import.test", "two@import.test", "three@import.test"} {
		if _, err := w.persons.GetByEmail(t.Context(), mustEmail(t, addr)); !errors.Is(err, person.ErrNotFound) {
			t.Errorf("%s: a person was stored by a dry run (err %v)", addr, err)
		}
	}
	if got := w.membersOfImport(t); len(got) != 0 {
		t.Errorf("memberships stored by a dry run: %d", len(got))
	}
	if len(w.events) != 0 || len(w.history.All()) != 0 {
		t.Errorf("events %v, history %v after a dry run", w.events, w.history.All())
	}
}

// The chunk event is the import-log and inbox fact and nothing else: no member ids, no manager counts.
func TestImportMembers_ChunkEventCarriesFactsOnly(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	w.withEmail(t, w.member(t, w.manager), "boss@import.test")
	if _, err := w.run(t, w.adminActor(t), false, reportingTo(importRow("r1@import.test", w.exec), "boss@import.test")); err != nil {
		t.Fatalf("commit: %v", err)
	}
	ev := w.eventsOf("identity.members_imported.v1")[0].event.(integrationevents.MembersImportedV1)
	typ := reflect.TypeOf(ev)
	for i := range typ.NumField() {
		if name := typ.Field(i).Name; name != "ChunkFacts" && name != "TenantIDClaim" {
			t.Errorf("MembersImportedV1 carries %s: the chunk event is facts only", name)
		}
	}
	if ev.Created != 1 {
		t.Errorf("Created = %d, want 1", ev.Created)
	}
}

func TestImportMembers_CommitCreatesInactiveMembers(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	admin := w.adminActor(t)
	results, err := w.run(t, admin, false,
		importRow("zed@import.test", w.exec), importRow("amy@import.test", w.exec, w.teamLead), importRow("max@import.test", w.teamLead))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 3)
	wantRoles := [][]role.ID{{w.exec.ID()}, {w.exec.ID(), w.teamLead.ID()}, {w.teamLead.ID()}}
	for i, r := range results {
		m, err := w.members.GetByID(t.Context(), awTenant, memberid.ID(r.ID))
		if err != nil {
			t.Fatalf("row %d: membership %q not stored: %v", i, r.ID, err)
		}
		if m.Status() != membership.StatusInactive || m.ImportID() != importID.String() || m.CreatedBy() != admin.MembershipID() {
			t.Errorf("row %d: status %v import %q created by %q", i, m.Status(), m.ImportID(), m.CreatedBy())
		}
		if !slices.Equal(m.RoleAssignments(), wantRoles[i]) {
			t.Errorf("row %d: roles %v, want %v", i, m.RoleAssignments(), wantRoles[i])
		}
		p, err := w.persons.GetByID(t.Context(), m.PersonID())
		if err != nil {
			t.Fatalf("row %d: person not stored: %v", i, err)
		}
		if p.FirstName() != "Asha" {
			t.Errorf("row %d: person name %q, want Asha", i, p.FirstName())
		}
	}
	// new persons are inserted in email order (the lock order of concurrent imports)
	if len(w.added) != 1 || !slices.Equal(w.added[0], []string{"amy@import.test", "max@import.test", "zed@import.test"}) {
		t.Errorf("persons added = %v, want one batch in email order", w.added)
	}
	got := w.eventsOf("identity.members_imported.v1")
	if len(got) != 1 || len(w.events) != 1 {
		t.Fatalf("events = %v, want one members_imported (the members' own Registered facts drain with the repository)", w.events)
	}
	ev, ok := got[0].event.(integrationevents.MembersImportedV1)
	if !ok {
		t.Fatalf("event type %T", got[0].event)
	}
	if ev.Created != 3 || ev.Failed != 0 || ev.Kind != bulkimport.KindUsers ||
		ev.FileName != "team.xlsx" || ev.ImportID != importID || ev.ChunkID != chunkID || !ev.LastChunk ||
		ev.TenantIDClaim.String() != awTenant.String() || ev.ActorMembershipID.String() != admin.MembershipID().String() ||
		!ev.At.Equal(testNow) {
		t.Errorf("event = %+v", ev)
	}
	if got[0].uow != 1 || w.uows != 1 {
		t.Errorf("event in unit of work %d of %d, want the one write", got[0].uow, w.uows)
	}
}

// Review M5: the creator is derived from the actor: a member of the company records their
// membership (above), staff acting into it record none (their membership is another company's).
func TestImportMembers_StaffImportRecordsNoCreator(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	results, err := w.run(t, superActor(t), false, importRow("staffed@import.test", w.exec))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 1)
	m, err := w.members.GetByID(t.Context(), awTenant, memberid.ID(results[0].ID))
	if err != nil {
		t.Fatalf("membership: %v", err)
	}
	if !m.CreatedBy().IsZero() {
		t.Errorf("created by %q, want none for a staff import", m.CreatedBy())
	}
}

func TestImportMembers_RowRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rows func(t *testing.T, w *importWorld) []command.ImportMemberRow
		want map[int]map[string][]string
	}{
		{"a blank first name", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			r := importRow("a@import.test", w.exec)
			r.FirstName = "  "
			return []command.ImportMemberRow{r}
		}, map[int]map[string][]string{0: {"first_name": {"required"}}}},
		{"a last name over 100 characters", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			r := importRow("a@import.test", w.exec)
			r.LastName = strings.Repeat("x", 101)
			return []command.ImportMemberRow{r}
		}, map[int]map[string][]string{0: {"last_name": {"too_long"}}}},
		{"a name with a direction override", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			r := importRow("a@import.test", w.exec)
			r.FirstName = "As\u202eha"
			return []command.ImportMemberRow{r}
		}, map[int]map[string][]string{0: {"first_name": {"invalid"}}}},
		{"a blank email", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{importRow(" ", w.exec)}
		}, map[int]map[string][]string{0: {"email": {"required"}}}},
		{"an address without a domain", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{importRow("a@", w.exec)}
		}, map[int]map[string][]string{0: {"email": {"invalid"}}}},
		{"no role", func(*testing.T, *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{importRow("a@import.test")}
		}, map[int]map[string][]string{0: {"role_ids": {"required"}}}},
		{"a role of another company", func(t *testing.T, w *importWorld) []command.ImportMemberRow {
			foreign := w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(77)), TenantID: otherTenant, Name: "Foreign", HierarchyLevel: 50, CreatedAt: testNow, IsActive: true})
			return []command.ImportMemberRow{importRow("a@import.test", foreign)}
		}, map[int]map[string][]string{0: {"role_ids": {"unknown_role"}}}},
		{"a role id that is no id", func(*testing.T, *importWorld) []command.ImportMemberRow {
			r := importRow("a@import.test")
			r.RoleIDs = []string{"sales"}
			return []command.ImportMemberRow{r}
		}, map[int]map[string][]string{0: {"role_ids": {"unknown_role"}}}},
		{"the owner role by an administrator", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{importRow("a@import.test", w.owner)}
		}, map[int]map[string][]string{0: {"role_ids": {"role_not_assignable"}}}},
		{"the same email twice", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{importRow("same@import.test", w.exec), importRow("SAME@import.test ", w.exec)}
		}, map[int]map[string][]string{1: {"email": {"duplicate_in_import"}}}},
		{"a manager address that is no address", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{reportingTo(importRow("a@import.test", w.exec), "boss@")}
		}, map[int]map[string][]string{0: {"manager_email": {"invalid"}}}},
		{"the row's own address as its manager", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{reportingTo(importRow("a@import.test", w.exec), "A@import.test")}
		}, map[int]map[string][]string{0: {"manager_email": {"manager_is_self"}}}},
		{"a manager nobody knows", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{reportingTo(importRow("a@import.test", w.exec), "ghost@import.test")}
		}, map[int]map[string][]string{0: {"manager_email": {"manager_not_found"}}}},
		{"a manager not more senior than the member", func(_ *testing.T, w *importWorld) []command.ImportMemberRow {
			return []command.ImportMemberRow{importRow("peer@import.test", w.exec), reportingTo(importRow("a@import.test", w.exec), "peer@import.test")}
		}, map[int]map[string][]string{1: {"manager_email": {"manager_not_eligible"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newImportWorld(t)
			rows := tc.rows(t, w)
			results, err := w.run(t, w.adminActor(t), true, rows...)
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			if len(results) != len(rows) {
				t.Fatalf("results = %d, want %d", len(results), len(rows))
			}
			if got := errorsOf(results); fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("errors = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestImportMembers_AlreadyMemberOfThisCompany(t *testing.T) {
	t.Parallel()
	for _, status := range []membership.Status{membership.StatusActive, membership.StatusInactive, membership.StatusLeft} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			w := newImportWorld(t)
			existing := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.exec.ID()}, Status: status, LeftAt: testNow})
			w.withEmail(t, existing, "known@import.test")
			results, err := w.run(t, w.adminActor(t), true, importRow("Known@Import.test", w.exec), importRow("new@import.test", w.exec))
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			want := map[int]map[string][]string{0: {"email": {"already_member"}}}
			if got := errorsOf(results); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("errors = %v, want %v", got, want)
			}
		})
	}
}

// ADR 0079 amendment, goal 7: a person known elsewhere joins like anyone else, no warning: the
// membership is the company's own and gets its own password at activation. The person's names
// stay theirs.
func TestImportMembers_PersonInAnotherCompanyJoins(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	p := w.seedPerson(t, person.ID(awID(600)), "elsewhere@import.test", "Kept", "Name")
	w.membershipElsewhere(t, p, membership.StatusActive)
	row := importRow("elsewhere@import.test", w.exec)
	row.FirstName, row.LastName = "Other", "Spelling"
	results, err := w.run(t, w.adminActor(t), false, row, importRow("fresh@import.test", w.exec))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 2)
	if len(results[0].Warnings) != 0 || len(results[1].Warnings) != 0 {
		t.Errorf("warnings = %v / %v, want none", results[0].Warnings, results[1].Warnings)
	}
	m, err := w.members.GetByID(t.Context(), awTenant, memberid.ID(results[0].ID))
	if err != nil || m.PersonID() != p.ID() || m.Status() != membership.StatusInactive {
		t.Fatalf("membership %v (err %v), want an Inactive membership of the existing person", m, err)
	}
	got, err := w.persons.GetByID(t.Context(), p.ID())
	if err != nil {
		t.Fatalf("person: %v", err)
	}
	if got.FirstName() != "Kept" || got.LastName() != "Name" {
		t.Errorf("the existing person changed: names %q %q", got.FirstName(), got.LastName())
	}
	if len(w.added) != 1 || !slices.Equal(w.added[0], []string{"fresh@import.test"}) {
		t.Errorf("persons added = %v, want only the new one", w.added)
	}
}

// A person who left another company, is switched off there or is in none joins the same way: no
// warning, no new person.
func TestImportMembers_PersonCurrentNowhereJoinsWithoutWarning(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	p := w.seedPerson(t, person.ID(awID(601)), "former@import.test", "Former", "Staff")
	w.membershipElsewhere(t, p, membership.StatusLeft)
	q := w.seedPerson(t, person.ID(awID(602)), "paused@import.test", "Paused", "Staff")
	w.membershipElsewhere(t, q, membership.StatusInactive)
	r := w.seedPerson(t, person.ID(awID(603)), "nowhere@import.test", "No", "Company")
	results, err := w.run(t, w.adminActor(t), false,
		importRow("former@import.test", w.exec), importRow("paused@import.test", w.exec), importRow("nowhere@import.test", w.exec))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 3)
	for i, want := range []*person.Person{p, q, r} {
		if len(results[i].Warnings) != 0 {
			t.Errorf("row %d: warnings %v, want none", i, results[i].Warnings)
		}
		m, err := w.members.GetByID(t.Context(), awTenant, memberid.ID(results[i].ID))
		if err != nil || m.PersonID() != want.ID() {
			t.Errorf("row %d: membership %v (err %v), want one of %s", i, m, err, want.ID())
		}
	}
	if len(w.added) != 0 {
		t.Errorf("persons added = %v, want none", w.added)
	}
}

func TestImportMembers_DryRunOfAKnownPersonIsPlain(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	p := w.seedPerson(t, person.ID(awID(600)), "elsewhere@import.test", "Kept", "Name")
	w.membershipElsewhere(t, p, membership.StatusActive)
	results, err := w.run(t, w.adminActor(t), true, importRow("elsewhere@import.test", w.exec))
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	requireAllOK(t, results, 1)
	if len(results[0].Warnings) != 0 || results[0].ID != "" {
		t.Errorf("dry run row = %+v, want ok with no warning and no id", results[0])
	}
}

// Review I2: a dry run judges every person the company does not hold as a fresh one, so its
// verdicts never tell whether an address belongs to a globally suspended or deactivated LeadKart
// person (here: one named as an in-chunk manager). The commit judges the real person.
func TestImportMembers_DryRunHidesASuspendedPerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		snap person.Snapshot
	}{
		{"globally suspended", person.Snapshot{ID: person.ID(awID(610)), FirstName: "Held", LastName: "Back", CreatedAt: testNow,
			IsActive: true, IsGloballySuspended: true, GlobalSuspensionReason: "fraud review", GloballySuspendedAt: testNow}},
		{"deactivated", person.Snapshot{ID: person.ID(awID(611)), FirstName: "Switched", LastName: "Off", CreatedAt: testNow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fresh := newImportWorld(t)
			freshResults, err := fresh.run(t, fresh.adminActor(t), true,
				importRow("nobody@import.test", fresh.teamLead), reportingTo(importRow("report@import.test", fresh.exec), "nobody@import.test"))
			if err != nil {
				t.Fatalf("dry run, fresh address: %v", err)
			}
			requireAllOK(t, freshResults, 2)

			w := newImportWorld(t)
			const addr = "known@import.test"
			tc.snap.Email = mustEmail(t, addr)
			if err := w.persons.Add(t.Context(), person.UnmarshalFromDB(tc.snap)); err != nil {
				t.Fatalf("add the person: %v", err)
			}
			rows := []command.ImportMemberRow{importRow(addr, w.teamLead), reportingTo(importRow("report@import.test", w.exec), addr)}
			results, err := w.run(t, w.adminActor(t), true, rows...)
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			if fmt.Sprint(results) != fmt.Sprint(freshResults) {
				t.Errorf("dry run = %+v, want what a fresh address answers: %+v", results, freshResults)
			}

			_, err = w.run(t, w.adminActor(t), false, rows...)
			var refused *bulkimport.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("commit err = %v, want RefusedError (the commit judges the real person)", err)
			}
			want := map[int]map[string][]string{1: {"manager_email": {"manager_not_eligible"}}}
			if got := errorsOf(refused.Results); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("commit errors = %v, want %v", got, want)
			}
		})
	}
}

func TestImportMembers_ManagerInChunkCreatedFirst(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	admin := w.adminActor(t)
	results, err := w.run(t, admin, false,
		reportingTo(importRow("report@import.test", w.exec), "lead@import.test"), importRow("lead@import.test", w.teamLead))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 2)
	report, err := w.members.GetByID(t.Context(), awTenant, memberid.ID(results[0].ID))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if report.ReportsTo() != memberid.ID(results[1].ID) {
		t.Errorf("report reports to %q, want the new lead %q", report.ReportsTo(), results[1].ID)
	}
	rows := w.history.All()
	if len(rows) != 1 || rows[0].MembershipID != report.ID() || rows[0].ManagerID != memberid.ID(results[1].ID) ||
		!rows[0].PreviousManagerID.IsZero() || rows[0].ChangedBy != admin.MembershipID() || rows[0].BatchID != chunkID.String() || !rows[0].ChangedAt.Equal(testNow) {
		t.Errorf("history = %+v, want one row none -> lead by the admin in this chunk", rows)
	}
}

// Review focus 2: a manager row in an earlier chunk is only known by manager_in_import in the dry
// run; the commit runs after that chunk landed, so a manager still unknown then is an error.
func TestImportMembers_ManagerFromEarlierChunk(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	row := reportingTo(importRow("report@import.test", w.exec), "later@import.test")
	row.ManagerInImport = true
	results, err := w.run(t, w.adminActor(t), true, row)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	requireAllOK(t, results, 1)

	_, err = w.run(t, w.adminActor(t), false, row)
	var refused *bulkimport.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("commit err = %v, want RefusedError", err)
	}
	want := map[int]map[string][]string{0: {"manager_email": {"manager_not_found"}}}
	if got := errorsOf(refused.Results); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("errors = %v, want %v", got, want)
	}
}

func TestImportMembers_ManagerLeftIsRowError(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	left := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.manager.ID()}, Status: membership.StatusLeft, LeftAt: testNow})
	w.withEmail(t, left, "gone@import.test")
	off := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.manager.ID()}, Status: membership.StatusInactive})
	w.withEmail(t, off, "off@import.test")
	results, err := w.run(t, w.adminActor(t), false,
		reportingTo(importRow("a@import.test", w.exec), "gone@import.test"), reportingTo(importRow("b@import.test", w.exec), "off@import.test"))
	var refused *bulkimport.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v (results %v), want RefusedError", err, results)
	}
	want := map[int]map[string][]string{0: {"manager_email": {"manager_left"}}}
	if got := errorsOf(refused.Results); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("errors = %v, want %v (an Inactive manager is fine)", got, want)
	}
}

func TestImportMembers_CycleIsRowError(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	results, err := w.run(t, w.adminActor(t), true,
		reportingTo(importRow("a@import.test", w.manager), "b@import.test"),
		reportingTo(importRow("b@import.test", w.manager), "a@import.test"),
		reportingTo(importRow("c@import.test", w.exec), "a@import.test"),
		importRow("d@import.test", w.exec))
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	want := map[int]map[string][]string{
		0: {"manager_email": {"manager_cycle"}},
		1: {"manager_email": {"manager_cycle"}},
		2: {"manager_email": {"manager_row_invalid"}},
	}
	if got := errorsOf(results); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("errors = %v, want %v", got, want)
	}
}

func TestImportMembers_TooDeep(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	chain := w.reportingChain(t, hierarchy.MaxReportingDepth, 1) // depths 0..63
	w.withEmail(t, chain[hierarchy.MaxReportingDepth-1], "deepest@import.test")
	level := func(n int) *role.Role {
		return w.addRole(t, 50000+n, fmt.Sprintf("import-%d", n), false, n)
	}
	results, err := w.run(t, superActor(t), true,
		reportingTo(importRow("c@import.test", level(92)), "b@import.test"),
		reportingTo(importRow("b@import.test", level(91)), "a@import.test"),
		reportingTo(importRow("a@import.test", level(90)), "deepest@import.test"))
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	// a sits at depth 64 (allowed); b would sit at 65
	want := map[int]map[string][]string{
		0: {"manager_email": {"manager_row_invalid"}},
		1: {"manager_email": {"manager_not_eligible"}},
	}
	if got := errorsOf(results); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("errors = %v, want %v", got, want)
	}
}

// Review focus 3: a commit with one failing row writes nothing and records the refusal in a unit
// of work of its own.
func TestImportMembers_CommitRefusedWritesNothing(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	_, err := w.run(t, w.adminActor(t), false,
		importRow("one@import.test", w.exec), importRow("two@", w.exec), importRow("three@import.test", w.exec))
	var refused *bulkimport.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want RefusedError", err)
	}
	if len(refused.Results) != 3 || !refused.Results[0].OK || refused.Results[1].OK || !refused.Results[2].OK {
		t.Fatalf("results = %+v, want ok, failed, ok", refused.Results)
	}
	for _, r := range refused.Results {
		if r.ID != "" {
			t.Errorf("row %d carries id %q on a refused chunk", r.Index, r.ID)
		}
	}
	if len(w.added) != 0 || len(w.membersOfImport(t)) != 0 || len(w.history.All()) != 0 {
		t.Errorf("writes on a refused chunk: persons %v, members %d, history %d", w.added, len(w.membersOfImport(t)), len(w.history.All()))
	}
	if len(w.events) != 1 || w.events[0].uow != 2 || w.uows != 2 {
		t.Fatalf("events = %+v in %d units of work, want one refusal in the second", w.events, w.uows)
	}
	ev, ok := w.events[0].event.(integrationevents.MemberImportRefusedV1)
	if !ok {
		t.Fatalf("event type %T, want MemberImportRefusedV1", w.events[0].event)
	}
	refusalChunk := bulkimport.RefusalChunkID(uuid.MustParse(awTenant.String()), importID, runCommandID)
	if ev.Failed != 1 || ev.Created != 0 || ev.ImportID != importID || ev.ChunkID != refusalChunk || ev.Kind != bulkimport.KindUsers ||
		ev.TenantIDClaim.String() != awTenant.String() || ev.Topic() != "identity.member_import_refused.v1" {
		t.Errorf("refusal = %+v", ev)
	}
}

func TestImportMembers_UniqueViolationIsConflict(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	w.memberships = conflictingMembers{w.members}
	_, err := w.run(t, w.adminActor(t), false, importRow("one@import.test", w.exec), importRow("two@import.test", w.exec))
	if !errors.Is(err, bulkimport.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	refusals := w.eventsOf("identity.member_import_refused.v1")
	if len(refusals) != 1 || len(w.eventsOf("identity.members_imported.v1")) != 0 || refusals[0].uow != 2 {
		t.Fatalf("events = %+v, want one refusal in its own unit of work", w.events)
	}
	if ev := refusals[0].event.(integrationevents.MemberImportRefusedV1); ev.Failed != 2 || ev.Created != 0 {
		t.Errorf("refusal counts created %d failed %d, want 0 and every row", ev.Created, ev.Failed)
	}
}

// The idempotency middleware replays only 2xx answers, so a refused commit retried under the same
// X-Command-Id runs again and is refused again. Both refusals name one chunk, derived from the command
// id (bulkimport.RefusalChunkID), so the import log counts the failed rows once. The conflict path
// does the same.
func TestImportMembers_ARetriedRefusalNamesTheSameChunk(t *testing.T) {
	t.Parallel()
	commandID := uuid.MustParse("0190c000-0000-7000-8000-0000000000c1")
	want := bulkimport.RefusalChunkID(uuid.MustParse(awTenant.String()), importID, commandID)
	refuseOnce := func(t *testing.T, w *importWorld, cmdID uuid.UUID) integrationevents.MemberImportRefusedV1 {
		t.Helper()
		before := len(w.eventsOf("identity.member_import_refused.v1"))
		_, err := w.handler().Handle(t.Context(), command.ImportMembersCommand{
			TenantID: awTenant, Actor: w.adminActor(t), CommandID: cmdID,
			Request: bulkimport.Request[command.ImportMemberRow]{ImportID: importID, FileName: "team.xlsx",
				Rows: []command.ImportMemberRow{importRow("one@import.test", w.exec), importRow("two@", w.exec)}},
		})
		if err == nil {
			t.Fatal("the chunk was not refused")
		}
		refusals := w.eventsOf("identity.member_import_refused.v1")
		if len(refusals) != before+1 {
			t.Fatalf("refusals = %d, want %d", len(refusals), before+1)
		}
		return refusals[len(refusals)-1].event.(integrationevents.MemberImportRefusedV1)
	}
	w := newImportWorld(t)
	first, retried := refuseOnce(t, w, commandID), refuseOnce(t, w, commandID)
	if first.ChunkID != want || retried.ChunkID != want || first.Failed != 1 || retried.Failed != 1 {
		t.Fatalf("refusal chunks %s / %s (failed %d / %d), want both %s", first.ChunkID, retried.ChunkID, first.Failed, retried.Failed, want)
	}
	if other := refuseOnce(t, w, uuid.MustParse("0190c000-0000-7000-8000-0000000000c2")); other.ChunkID == want {
		t.Fatal("another command id named the same refusal chunk")
	}

	c := newImportWorld(t)
	c.memberships = conflictingMembers{c.members}
	_, err := c.handler().Handle(t.Context(), command.ImportMembersCommand{
		TenantID: awTenant, Actor: c.adminActor(t), CommandID: commandID,
		Request: bulkimport.Request[command.ImportMemberRow]{ImportID: importID, FileName: "team.xlsx",
			Rows: []command.ImportMemberRow{importRow("one@import.test", c.exec)}},
	})
	if !errors.Is(err, bulkimport.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if ev := c.eventsOf("identity.member_import_refused.v1")[0].event.(integrationevents.MemberImportRefusedV1); ev.ChunkID != want {
		t.Fatalf("conflict refusal chunk %s, want %s", ev.ChunkID, want)
	}
}

// A commit is a command: without X-Command-Id a retry after a lost answer would be judged again
// (every row already_member, the import logged as stopped) and a retried refusal would count twice.
// It is refused before the budget or anything else is touched; a dry run needs no command id.
func TestImportMembers_ACommitWithoutACommandIDIsRefused(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	send := func(dryRun bool) error {
		_, err := w.handler().Handle(t.Context(), command.ImportMembersCommand{
			TenantID: awTenant, Actor: w.adminActor(t),
			Request: bulkimport.Request[command.ImportMemberRow]{DryRun: dryRun, ImportID: importID, FileName: "team.xlsx",
				Rows: []command.ImportMemberRow{importRow("one@import.test", w.exec)}},
		})
		return err
	}
	if err := send(false); !errors.Is(err, bulkimport.ErrCommandIDRequired) {
		t.Fatalf("commit err = %v, want ErrCommandIDRequired", err)
	}
	if w.reads != 0 || w.lock.calls != 0 || w.uows != 0 || len(w.events) != 0 {
		t.Errorf("reads %d, locks %d, units of work %d, events %d: want none", w.reads, w.lock.calls, w.uows, len(w.events))
	}
	if err := send(true); err != nil {
		t.Fatalf("dry run without a command id: %v", err)
	}
}

func TestImportMembers_AuthorityBeforeAnyRead(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	member := w.member(t, w.exec)
	actor := actorAs(t, member.ID(), authority.RankUser, permission.IdentityPermissions.Users.Import)
	_, err := w.run(t, actor, false, importRow("one@import.test", w.exec))
	if !errors.Is(err, authority.ErrAdminTierOnly) {
		t.Fatalf("err = %v, want ErrAdminTierOnly", err)
	}
	if w.reads != 0 || w.lock.calls != 0 || w.uows != 0 {
		t.Errorf("reads %d, locks %d, units of work %d: want none before the authority answer", w.reads, w.lock.calls, w.uows)
	}
}

// registeredOf is the Registered fact a stored imported member carries.
func (w *importWorld) registeredOf(t *testing.T, id string) membership.Registered {
	t.Helper()
	m, err := w.memberships.GetByID(t.Context(), awTenant, memberid.ID(id))
	if err != nil {
		t.Fatalf("membership %s not stored: %v", id, err)
	}
	for _, e := range m.PullEvents() {
		if r, ok := e.(membership.Registered); ok {
			return r
		}
	}
	t.Fatalf("membership %s recorded no Registered", id)
	return membership.Registered{}
}

// The manager's Active-ness is a fact of each member's registration (the notice to the manager reads
// it from members_registered): an existing Active manager is told, a manager created in the same
// chunk (Inactive) is not, and the member at the top of the tree names none.
func TestImportMembers_RegisteredCarriesTheManagerAndWhetherActive(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	m := w.withEmail(t, w.member(t, w.manager), "existing.manager@import.test")
	results, err := w.run(t, w.adminActor(t), false,
		reportingTo(importRow("r1@import.test", w.exec), "existing.manager@import.test"),
		reportingTo(importRow("r2@import.test", w.exec), "EXISTING.manager@import.test"),
		importRow("lead@import.test", w.teamLead),
		reportingTo(importRow("r3@import.test", w.exec), "lead@import.test"))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 4)
	for i, want := range []struct {
		reportsTo memberid.ID
		active    bool
	}{{m.ID(), true}, {m.ID(), true}, {"", false}, {memberid.ID(results[2].ID), false}} {
		r := w.registeredOf(t, results[i].ID)
		if r.ReportsTo != want.reportsTo || r.ReportsToActive != want.active || r.Source != membership.SourceImport {
			t.Errorf("row %d: Registered = %+v, want reports to %q (active %v)", i, r, want.reportsTo, want.active)
		}
	}
	if len(w.history.All()) != 3 {
		t.Errorf("history rows = %d, want 3", len(w.history.All()))
	}
}

// Only an Active manager is told: a switched-off manager, and a manager the same import created
// Inactive in an earlier chunk, take their reports with ReportsToActive false; an Active manager
// still carries true.
func TestImportMembers_RegisteredSkipsInactiveManagers(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	w.withEmail(t, w.member(t, w.manager), "active.manager@import.test")
	off := w.memberSnap(t, membership.Snapshot{RoleAssignments: []role.ID{w.manager.ID()}, Status: membership.StatusInactive})
	w.withEmail(t, off, "off.manager@import.test")

	// chunk 1 of the import creates the manager, Inactive
	if _, err := w.run(t, w.adminActor(t), false, importRow("boss@import.test", w.manager)); err != nil {
		t.Fatalf("chunk 1: %v", err)
	}
	imported := w.membersOfImport(t)
	if len(imported) != 1 || imported[0].Status() != membership.StatusInactive {
		t.Fatalf("chunk 1 members = %+v, want one Inactive", imported)
	}
	w.members.RecordEmail(imported[0].PersonID(), mustEmail(t, "boss@import.test"))

	// chunk 2 puts a report under each manager
	results, err := w.run(t, w.adminActor(t), false,
		reportingTo(importRow("r1@import.test", w.exec), "active.manager@import.test"),
		reportingTo(importRow("r2@import.test", w.exec), "off.manager@import.test"),
		reportingTo(importRow("r3@import.test", w.exec), "boss@import.test"))
	if err != nil {
		t.Fatalf("chunk 2: %v", err)
	}
	requireAllOK(t, results, 3)
	for i, wantActive := range []bool{true, false, false} {
		if r := w.registeredOf(t, results[i].ID); r.ReportsTo.IsZero() || r.ReportsToActive != wantActive {
			t.Errorf("row %d: Registered = %+v, want reports_to_active %v", i, r, wantActive)
		}
	}
	if len(w.history.All()) != 3 {
		t.Errorf("history rows = %d, want 3: every report still takes its manager", len(w.history.All()))
	}
}

// Owner decision 2026-12-08: a LeadKart staff email (a current member of the platform tenant) is
// never attached to a company by an import: the row fails with staff_email, in the dry run too
// (the typed refusal is the only thing the import tells about the address), and the commit writes
// nothing for the chunk.
func TestImportMembers_StaffEmailIsRefused(t *testing.T) {
	t.Parallel()
	for _, status := range []membership.Status{membership.StatusActive, membership.StatusInactive} {
		for _, dryRun := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s dry run %v", status, dryRun), func(t *testing.T) {
				t.Parallel()
				w := newImportWorld(t)
				staff := w.seedPerson(t, person.ID(awID(620)), "staffer@import.test", "Lead", "Kart")
				w.next++
				if err := w.members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(w.next)), PersonID: staff.ID(),
					TenantID: importPlatform, Status: status, JoinedAt: testNow})); err != nil {
					t.Fatal(err)
				}
				admin := actorAsWithin(t, w.member(t, w.admin).ID(), importPlatform, authority.RankAdmin, tenantAdminEffective()...)
				results, err := w.run(t, admin, dryRun, importRow("staffer@import.test", w.exec), importRow("fresh@import.test", w.exec))
				if !dryRun {
					var refused *bulkimport.RefusedError
					if !errors.As(err, &refused) {
						t.Fatalf("commit with a staff row: %v, want the chunk refused", err)
					}
					results = refused.Results
				} else if err != nil {
					t.Fatalf("dry run: %v", err)
				}
				want := map[int]map[string][]string{0: {"email": {"staff_email"}}}
				if got := errorsOf(results); fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("errors = %v, want %v", got, want)
				}
			})
		}
	}
}

// importPlatform is LeadKart's own tenant in the import tests.
const importPlatform = tenancy.ID("55555555-5555-5555-5555-555555555555")

// actorAsWithin is actorAs knowing the platform tenant (production actors always do: authn
// resolves it from the database).
func actorAsWithin(t *testing.T, id memberid.ID, platform tenancy.ID, rank authority.Rank, perms ...string) authority.Actor {
	t.Helper()
	r := rank.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: id, TenantID: awTenant, Rank: &r, EffectivePermissions: perms,
		MayManageRoles: true, PlatformTenantID: platform})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	return a
}

// ADR 0076 4.1 step 1: POST /users takes an optional manager, decided by the same rules as
// PUT /users/{id}/manager, and the first reporting-line history row is written with the member.
func TestCreateUser_ManagerIsSetAndRecorded(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	ownerM := w.member(t, w.owner)
	mgr := w.memberReporting(t, ownerM.ID(), w.manager)
	h, _ := w.createUserHandler(t)
	admin := w.adminActor(t)

	cmd := createUserCmd(t, faketest.New(t).Email("joiner"), admin)
	cmd.ManagerID = mgr.ID()
	cmd.ManagerReason = "joins the north team"
	res, err := h.Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("create with a manager: %v", err)
	}
	got, err := w.members.GetByID(t.Context(), awTenant, res.MembershipID)
	if err != nil {
		t.Fatalf("load the new member: %v", err)
	}
	if got.ReportsTo() != mgr.ID() {
		t.Fatalf("new member reports to %q, want %q", got.ReportsTo(), mgr.ID())
	}
	rows := historyOf(t, w, res.MembershipID)
	if len(rows) != 1 || !rows[0].PreviousManagerID.IsZero() || rows[0].ManagerID != mgr.ID() ||
		rows[0].ChangedBy != admin.MembershipID() || rows[0].Reason != "joins the north team" {
		t.Fatalf("history = %+v, want one row none -> %s by %s", rows, mgr.ID(), admin.MembershipID())
	}
}

func TestCreateUser_WithoutAManagerWritesNoHistory(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	h, _ := w.createUserHandler(t)
	if _, err := h.Handle(t.Context(), createUserCmd(t, faketest.New(t).Email("solo"), w.adminActor(t))); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := w.history.All(); len(got) != 0 {
		t.Fatalf("history = %+v, want none", got)
	}
}

// The manager is judged exactly as PUT manager judges it, and a refusal creates nobody.
func TestCreateUser_ManagerRefusalsCreateNoOne(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		manager func(t *testing.T, w *authzWorld, owner *membership.Membership) memberid.ID
		want    error
	}{
		{"an unknown manager", func(*testing.T, *authzWorld, *membership.Membership) memberid.ID { return memberid.ID(awID(7777)) }, authority.ErrManagerNotEligible},
		{"a manager who has left", func(t *testing.T, w *authzWorld, owner *membership.Membership) memberid.ID {
			return w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.manager}), ReportsTo: owner.ID(), Status: membership.StatusLeft, LeftAt: testNow}).ID()
		}, authority.ErrManagerNotEligible},
		{"a manager more senior than the actor", func(_ *testing.T, _ *authzWorld, owner *membership.Membership) memberid.ID { return owner.ID() }, authority.ErrInsufficientRank},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAuthzWorld(t)
			ownerM := w.member(t, w.owner)
			h, persons := w.createUserHandler(t)
			cmd := createUserCmd(t, faketest.New(t).Email("nobody"), w.adminActor(t))
			cmd.ManagerID = tc.manager(t, w, ownerM)
			if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if _, err := persons.GetByEmail(t.Context(), cmd.Email); err == nil {
				t.Error("the person was created although the manager was refused")
			}
			if got := w.history.All(); len(got) != 0 {
				t.Errorf("history = %+v after a refusal", got)
			}
		})
	}
}

// The registration of a manually added member carries the manager they were placed under and whether
// that manager is Active: the facts the manager's notice is read from (design 4.8).
func TestCreateUser_RegisteredCarriesTheManagerAndWhetherActive(t *testing.T) {
	t.Parallel()
	registeredOf := func(t *testing.T, w *authzWorld, id memberid.ID) membership.Registered {
		t.Helper()
		got, err := w.members.GetByID(t.Context(), awTenant, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range got.PullEvents() {
			if r, ok := e.(membership.Registered); ok {
				return r
			}
		}
		t.Fatal("no Registered event recorded")
		return membership.Registered{}
	}
	t.Run("with an Active manager", func(t *testing.T) {
		t.Parallel()
		w := newAuthzWorld(t)
		mgr := w.memberReporting(t, w.member(t, w.owner).ID(), w.manager)
		h, _ := w.createUserHandler(t)
		cmd := createUserCmd(t, faketest.New(t).Email("joiner"), w.adminActor(t))
		cmd.ManagerID = mgr.ID()
		res, err := h.Handle(t.Context(), cmd)
		if err != nil {
			t.Fatal(err)
		}
		r := registeredOf(t, w, res.MembershipID)
		if r.Source != membership.SourceManual || r.ReportsTo != mgr.ID() || !r.ReportsToActive {
			t.Fatalf("got %+v, want manual, reports to %s, active", r, mgr.ID())
		}
	})
	t.Run("without a manager", func(t *testing.T) {
		t.Parallel()
		w := newAuthzWorld(t)
		h, _ := w.createUserHandler(t)
		res, err := h.Handle(t.Context(), createUserCmd(t, faketest.New(t).Email("solo"), w.adminActor(t)))
		if err != nil {
			t.Fatal(err)
		}
		r := registeredOf(t, w, res.MembershipID)
		if !r.ReportsTo.IsZero() || r.ReportsToActive {
			t.Fatalf("got %+v, want no manager", r)
		}
	})
}

// Review FG-I1: the Home's approvals widget reads a bounded, constant number of rows however long
// the queue is. One window of the oldest pending requests, the count a floor when more wait.
func TestOldestDecidable_CostsTheSameForAShortAndALongQueue(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	perms := []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Crm.Leads.Assign}
	var lastLimit int
	run := func(requesters int) (res query.OldestDecidablePermissionRequestsResult, first *permissionrequest.Request, txs int, n tallyCounts) {
		w := newPRWorld(t)
		c := w.cast(t)
		n = tallyCounts{}
		h := query.NewOldestDecidablePermissionRequestsHandler(txCounter{n: &txs}, w.reqs, command.NewAuthorityReads(tallyMembers{Repository: w.members, n: n}, tallyRoles{Repository: w.roles, n: n}, tallyPersons{Repository: anyPersons{}, n: n}), awClock)
		for range requesters {
			m := w.member(t, w.exec)
			for _, perm := range perms {
				r := w.pending(t, m, perm, 0)
				if first == nil {
					first = r
				}
			}
		}
		admin := actorAs(t, c.admin.ID(), authority.RankAdmin)
		res, err := h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: admin, Rows: 5})
		require.NoError(t, err)
		lastLimit = w.reqs.LastOldestLimit()
		return res, first, txs, n
	}
	short, firstShort, txsShort, nShort := run(3) // 9 waiting
	long, firstLong, txsLong, nLong := run(90)    // 270 waiting
	require.EqualValues(t, 9, short.Count)
	require.False(t, short.Capped, "everything waiting was read: the count is exact")
	require.Equal(t, 5, lastLimit, "only the rows the widget shows are read, never the 100 the count spans: the store keeps only decidable ones, so no slack is needed")
	require.EqualValues(t, 100, long.Count, "the count is its own bounded count, capped at 100")
	require.True(t, long.Capped, "more wait than the window: the count is a floor")
	require.Len(t, short.Oldest, 5)
	require.Len(t, long.Oldest, 5)
	require.Equal(t, firstShort.ID().String(), short.Oldest[0].ID, "the longest-waiting comes first")
	require.Equal(t, firstLong.ID().String(), long.Oldest[0].ID)
	require.Equal(t, 1, txsShort)
	require.Equal(t, 1, txsLong, "one read transaction, not one per window")
	require.Zero(t, nShort["members.GetByIDs"]+nLong["members.GetByIDs"], "no requester is projected: the store applies the rule the rows and the count share")
	require.Equal(t, nShort, nLong, "the same reads (the caller's own fresh facts) for a short and a long queue")
}

// Review FA-I4: the count is the set the caller may decide, by the rows' own rule. The oldest
// twelve requests wait for members an Administrator does not outrank (the owner, another
// Administrator); two the Administrator may decide wait behind them (a manager's, and one of a
// member who left, which the policy still lets them deny). The card says 2 over those 2 rows, the
// same requests the approver queue lists, never "14 for you" over an empty list.
func TestOldestDecidable_CountsOnlyWhatTheCallerMayDecide(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	h := query.NewOldestDecidablePermissionRequestsHandler(fakeUoW{}, w.reqs, command.NewAuthorityReads(w.members, w.roles, anyPersons{}), awClock)
	owner, peer := w.member(t, w.owner), w.member(t, w.admin)
	for _, perm := range []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Crm.Leads.Assign, p.Tasks.WorkItems.Reassign, p.Users.View, p.Roles.View} {
		w.pending(t, owner, perm, 0)
		w.pending(t, peer, perm, 0)
	}
	mgrs := w.pending(t, c.mgr, p.Crm.Leads.ReadAll, 0)
	left := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.exec}), Status: membership.StatusLeft, LeftAt: testNow})
	leftReq := w.pending(t, left, p.Crm.Leads.Read, 0)
	w.pending(t, c.admin, p.Crm.Leads.Assign, 0) // the caller's own: never theirs to decide

	admin := actorAs(t, c.admin.ID(), authority.RankAdmin)
	res, err := h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: admin, Rows: 5})
	require.NoError(t, err)
	require.EqualValues(t, 2, res.Count, "only what the Administrator may decide: no request of a member they do not outrank, never their own")
	require.False(t, res.Capped)
	var got []permissionrequest.ID
	for _, r := range res.Oldest {
		got = append(got, permissionrequest.ID(r.ID))
	}
	require.Equal(t, []permissionrequest.ID{mgrs.ID(), leftReq.ID()}, got, "the rows are the counted set, oldest first")
	var queued []permissionrequest.ID
	for _, it := range w.queueAs(t, admin).Page.Items {
		queued = append(queued, it.Request.ID())
	}
	require.ElementsMatch(t, queued, got, "the same requests the approver queue lists")
}

// The same authority rules as the queue: nothing for a caller who decides nothing, and only the
// reports of a manager below the Admin tier.
func TestOldestDecidable_FollowsTheQueuesRules(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	var txs int
	n := tallyCounts{}
	h := query.NewOldestDecidablePermissionRequestsHandler(txCounter{n: &txs}, w.reqs, command.NewAuthorityReads(tallyMembers{Repository: w.members, n: n}, tallyRoles{Repository: w.roles, n: n}, tallyPersons{Repository: anyPersons{}, n: n}), awClock)
	mine := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	for range 4 {
		w.pending(t, w.member(t, w.exec), p.Crm.Leads.Read, 0)
	}
	exec := actorAs(t, c.other.ID(), authority.RankUser, p.Crm.Leads.Read)
	res, err := h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: exec, Rows: 5})
	require.NoError(t, err)
	require.Zero(t, res.Count)
	require.Empty(t, res.Oldest)
	require.Zero(t, txs+len(n), "a caller who can decide nothing costs no read")

	tl := actorAs(t, c.tl.ID(), authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	res, err = h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: tl, Rows: 5})
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Count)
	require.Len(t, res.Oldest, 1)
	require.Equal(t, mine.ID().String(), res.Oldest[0].ID)

	_, err = h.Handle(t.Context(), query.OldestDecidablePermissionRequestsQuery{TenantID: awTenant, Rows: 5})
	require.ErrorIs(t, err, authority.ErrNoAuthority, "the zero actor is refused")
}

// reportingChain builds n members, each holding its own role one level more junior than the
// previous (so every link is a legal manager link) and each reporting to the one before; the
// first is a root. chain[i] sits at depth i.
func (w *authzWorld) reportingChain(t *testing.T, n int, firstLevel int) []*membership.Membership {
	t.Helper()
	out := make([]*membership.Membership, 0, n)
	var prev memberid.ID
	for i := range n {
		r := w.addRole(t, 20000+w.next*100+i, fmt.Sprintf("chain-%d-%d", w.next, i), false, firstLevel+i)
		m := w.memberReporting(t, prev, r)
		out = append(out, m)
		prev = m.ID()
	}
	return out
}

// ADR 0076 W10 (amends ADR 0069 D8): when the requester's manager has left, the nearest active
// member above them decides, in every place the decision is made: approve, deny, the view gate
// and the approver queue. The stored link is never rewritten.
func TestPermissionRequest_TheEffectiveManagerDecidesWhenTheManagerHasLeft(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	mgr := w.member(t, w.manager)
	tlGone := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.teamLead}), ReportsTo: mgr.ID(), Status: membership.StatusLeft, LeftAt: testNow})
	exec := w.memberReporting(t, tlGone.ID(), w.exec)
	peerMgr := w.member(t, w.manager) // a manager of another team: not above the requester
	mgrActor := actorAs(t, mgr.ID(), authority.RankManager, p.Crm.Leads.Read, p.Roles.Approve)
	peerActor := actorAs(t, peerMgr.ID(), authority.RankManager, p.Crm.Leads.Read, p.Roles.Approve)

	// the queue filter of the real adapter is the closure through inactive members; the fake takes a lookup
	w.reqs.ManagerLookup(func(id memberid.ID) memberid.ID {
		m, err := w.members.GetByID(t.Context(), awTenant, id)
		for err == nil && !m.ReportsTo().IsZero() {
			up, uerr := w.members.GetByID(t.Context(), awTenant, m.ReportsTo())
			if uerr != nil || up.Status() == membership.StatusActive {
				return m.ReportsTo()
			}
			m = up
		}
		return ""
	})
	denied := w.pending(t, exec, p.Crm.Leads.Read, 0)
	asked := w.pending(t, w.memberReporting(t, tlGone.ID(), w.exec), p.Crm.Leads.Read, 0)

	if _, err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: denied.ID(), Actor: mgrActor}); err != nil {
		t.Errorf("the effective manager may see the request: %v", err)
	}
	if _, err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: denied.ID(), Actor: peerActor}); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("a manager of another team must not: %v, want not found", err)
	}
	queue, err := w.queue.Handle(t.Context(), command.ListDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: mgrActor})
	if err != nil || len(queue.Page.Items) != 2 {
		t.Fatalf("queue of the effective manager = %d items, err %v, want both requests", len(queue.Page.Items), err)
	}
	for _, it := range queue.Page.Items {
		if !it.CanApprove {
			t.Errorf("request %s: can_approve false, want true", it.Request.ID())
		}
	}
	if err := w.approveAs(peerActor, asked); err == nil {
		t.Error("a manager of another team approved the request")
	}
	if err := w.approveAs(mgrActor, asked); err != nil {
		t.Errorf("the effective manager approves: %v", err)
	}
	if err := w.denyAs(mgrActor, denied); err != nil {
		t.Errorf("the effective manager denies: %v", err)
	}
	if got, _ := w.members.GetByID(t.Context(), awTenant, exec.ID()); got.ReportsTo() != tlGone.ID() {
		t.Errorf("the stored manager link was rewritten: %s, want %s", got.ReportsTo(), tlGone.ID())
	}
}

// ADR 0076 H8: the manager command refuses a tree deeper than MaxReportingDepth in total: the
// manager's depth from its root, plus one, plus the height of the subtree under the member
// (before this change only the chain above the manager was bounded, so a deep subtree could be
// attached under a deep chain).
func TestAssignUserManager_RefusesATreeDeeperThanTheCap(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	chain := w.reportingChain(t, hierarchy.MaxReportingDepth+1, 1) // depths 0..64
	h := w.handlers().setMgr
	run := func(sub, mgr memberid.ID) error {
		return h.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: sub, ManagerID: mgr, Actor: superActor(t)})
	}
	member := func(level int) *membership.Membership {
		r := w.addRole(t, 30000+w.next, fmt.Sprintf("leaf-%d", w.next), false, level)
		return w.member(t, r)
	}
	// a lone member (height 0) fits at depth 64 and not at depth 65
	if err := run(member(90).ID(), chain[hierarchy.MaxReportingDepth-1].ID()); err != nil {
		t.Errorf("a member under the member at depth 63 would sit at depth 64: %v", err)
	}
	if err := run(member(91).ID(), chain[hierarchy.MaxReportingDepth].ID()); !errors.Is(err, authority.ErrManagerNotEligible) {
		t.Errorf("a member under the member at depth 64 would sit at depth 65: got %v, want ErrManagerNotEligible", err)
	}
	// a member with three levels under it: manager depth + 1 + 3 must stay within 64
	withSubtree := func(top int) *membership.Membership {
		root := member(top)
		prev := root.ID()
		for i := 1; i <= 3; i++ {
			r := w.addRole(t, 40000+w.next, fmt.Sprintf("sub-%d", w.next), false, top+i)
			prev = w.memberReporting(t, prev, r).ID()
		}
		return root
	}
	if err := run(withSubtree(70).ID(), chain[hierarchy.MaxReportingDepth-4].ID()); err != nil {
		t.Errorf("manager at depth 60 + 1 + a subtree of height 3 = 64 must be allowed: %v", err)
	}
	if err := run(withSubtree(75).ID(), chain[hierarchy.MaxReportingDepth-3].ID()); !errors.Is(err, authority.ErrManagerNotEligible) {
		t.Errorf("manager at depth 61 + 1 + a subtree of height 3 = 65: got %v, want ErrManagerNotEligible", err)
	}
}
