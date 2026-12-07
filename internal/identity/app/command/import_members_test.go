package command_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// otherTenant is a second company for people who belong elsewhere.
const otherTenant = tenant.ID("44444444-4444-4444-4444-444444444444")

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

func (conflictingMembers) AddMany(context.Context, tenant.ID, []*membership.Membership) error {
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

type fakeBudget struct {
	refuse bool
	keys   []string
}

func (b *fakeBudget) Allow(key string) (bool, time.Duration) {
	b.keys = append(b.keys, key)
	if b.refuse {
		return false, 3 * time.Second
	}
	return true, 0
}

type importWorld struct {
	*authzWorld
	persons     *persontest.FakeRepository
	memberships membership.Repository
	budget      *fakeBudget
	uows        int
	events      []enqueued
	reads       int
	added       [][]string
	nextID      int
}

func newImportWorld(t *testing.T) *importWorld {
	t.Helper()
	w := &importWorld{authzWorld: newAuthzWorld(t), persons: persontest.NewFakeRepository(), budget: &fakeBudget{}, nextID: 1000}
	w.memberships = w.members
	return w
}

func (w *importWorld) handler() command.ImportMembersHandler {
	persons := importPersons{createUserPersons: createUserPersons{w.persons}, reads: &w.reads, added: &w.added}
	newPersonID := func() person.ID { w.nextID++; return person.ID(awID(w.nextID)) }
	newMembershipID := func() membership.ID { w.nextID++; return membership.ID(awID(w.nextID)) }
	return command.NewImportMembersHandler(numberedUoW{&w.uows}, persons, w.memberships, w.roles, w.history, w.lock,
		recordingEvents{&w.events}, w.budget, awClock, newPersonID, newMembershipID, func() uuid.UUID { return chunkID })
}

func (w *importWorld) run(t *testing.T, actor authority.Actor, dryRun bool, rows ...command.ImportMemberRow) ([]bulkimport.RowResult, error) {
	t.Helper()
	res, err := w.handler().Handle(t.Context(), command.ImportMembersCommand{
		TenantID: awTenant, Actor: actor, CommandID: runCommandID,
		Request: bulkimport.Request[command.ImportMemberRow]{DryRun: dryRun, ImportID: importID, FileName: "team.xlsx", LastChunk: true, Rows: rows},
	})
	return res.Results, err
}

// seedPerson stores a person with a credential of their own.
func (w *importWorld) seedPerson(t *testing.T, id person.ID, addr, first, last string) *person.Person {
	t.Helper()
	hash, err := person.NewPasswordHash("$argon2id$v=19$m=65536,t=3,p=4$YWJjZGVmZ2g$ZS1zdHViLWhhc2gtdGVzdC1maXh0dXJlLW9ubHk")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	p, err := person.New(id, mustEmail(t, addr), first, last, hash, testNow)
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
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(w.next)), PersonID: p.ID(), TenantID: otherTenant, Status: status, JoinedAt: testNow})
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
	ids := make([]uuid.UUID, 0, 3)
	for i, r := range results {
		m, err := w.members.GetByID(t.Context(), awTenant, membership.ID(r.ID))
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
		if p.HasCredential() || p.FirstName() != "Asha" {
			t.Errorf("row %d: person credential %v name %q, want none and Asha", i, p.HasCredential(), p.FirstName())
		}
		ids = append(ids, uuid.MustParse(r.ID))
	}
	// new persons are inserted in email order (the lock order of concurrent imports)
	if len(w.added) != 1 || !slices.Equal(w.added[0], []string{"amy@import.test", "max@import.test", "zed@import.test"}) {
		t.Errorf("persons added = %v, want one batch in email order", w.added)
	}
	got := w.eventsOf("identity.members_imported.v1")
	if len(got) != 1 || len(w.events) != 1 {
		t.Fatalf("events = %v, want one members_imported", w.events)
	}
	ev, ok := got[0].event.(integrationevents.MembersImportedV1)
	if !ok {
		t.Fatalf("event type %T", got[0].event)
	}
	if !slices.Equal(ev.MembershipIDs, ids) || ev.Created != 3 || ev.Failed != 0 || ev.Kind != bulkimport.KindUsers ||
		ev.FileName != "team.xlsx" || ev.ImportID != importID || ev.ChunkID != chunkID || !ev.LastChunk ||
		ev.TenantIDClaim.String() != awTenant.String() || ev.ActorMembershipID.String() != admin.MembershipID().String() ||
		!ev.At.Equal(testNow) || len(ev.ManagerReports) != 0 {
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
	m, err := w.members.GetByID(t.Context(), awTenant, membership.ID(results[0].ID))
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

func TestImportMembers_PersonInAnotherCompanyJoins(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	p := w.seedPerson(t, person.ID(awID(600)), "elsewhere@import.test", "Kept", "Name")
	w.membershipElsewhere(t, p, membership.StatusActive)
	hash := p.PasswordHash()
	row := importRow("elsewhere@import.test", w.exec)
	row.FirstName, row.LastName = "Other", "Spelling"
	results, err := w.run(t, w.adminActor(t), false, row, importRow("fresh@import.test", w.exec))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAllOK(t, results, 2)
	if !slices.Equal(results[0].Warnings, []string{"person_existed"}) || len(results[1].Warnings) != 0 {
		t.Errorf("warnings = %v / %v, want person_existed on the first row only", results[0].Warnings, results[1].Warnings)
	}
	m, err := w.members.GetByID(t.Context(), awTenant, membership.ID(results[0].ID))
	if err != nil || m.PersonID() != p.ID() || m.Status() != membership.StatusInactive {
		t.Fatalf("membership %v (err %v), want an Inactive membership of the existing person", m, err)
	}
	got, err := w.persons.GetByID(t.Context(), p.ID())
	if err != nil {
		t.Fatalf("person: %v", err)
	}
	if got.PasswordHash() != hash || got.FirstName() != "Kept" || got.LastName() != "Name" {
		t.Errorf("the existing person changed: names %q %q, credential kept %v", got.FirstName(), got.LastName(), got.PasswordHash() == hash)
	}
	if len(w.added) != 1 || !slices.Equal(w.added[0], []string{"fresh@import.test"}) {
		t.Errorf("persons added = %v, want only the new one", w.added)
	}
}

// Pre-flight F7 as amended (owner decision 2026-12-08): a person still with no other company joins
// without the warning, credential untouched (activation issues them a temporary password later);
// one switched off in another company is still with it and keeps their login: warned, as for
// an Active one.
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
		if warned := slices.Equal(results[i].Warnings, []string{"person_existed"}); warned != (want == q) || (!warned && len(results[i].Warnings) != 0) {
			t.Errorf("row %d: warnings %v, want person_existed only for the switched-off person", i, results[i].Warnings)
		}
		m, err := w.members.GetByID(t.Context(), awTenant, membership.ID(results[i].ID))
		if err != nil || m.PersonID() != want.ID() {
			t.Errorf("row %d: membership %v (err %v), want one of %s", i, m, err, want.ID())
		}
		got, _ := w.persons.GetByID(t.Context(), want.ID())
		if got.PasswordHash() != want.PasswordHash() {
			t.Errorf("row %d: the credential changed", i)
		}
	}
	if len(w.added) != 0 {
		t.Errorf("persons added = %v, want none", w.added)
	}
}

func TestImportMembers_DryRunHidesPersonExisted(t *testing.T) {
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
	report, err := w.members.GetByID(t.Context(), awTenant, membership.ID(results[0].ID))
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if report.ReportsTo() != membership.ID(results[1].ID) {
		t.Errorf("report reports to %q, want the new lead %q", report.ReportsTo(), results[1].ID)
	}
	rows := w.history.All()
	if len(rows) != 1 || rows[0].MembershipID != report.ID() || rows[0].ManagerID != membership.ID(results[1].ID) ||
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
	if w.reads != 0 || len(w.budget.keys) != 0 || w.lock.calls != 0 || w.uows != 0 || len(w.events) != 0 {
		t.Errorf("reads %d, budget %v, locks %d, units of work %d, events %d: want none", w.reads, w.budget.keys, w.lock.calls, w.uows, len(w.events))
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
	if w.reads != 0 || len(w.budget.keys) != 0 || w.lock.calls != 0 || w.uows != 0 {
		t.Errorf("reads %d, budget %v, locks %d, units of work %d: want none before the authority answer", w.reads, w.budget.keys, w.lock.calls, w.uows)
	}
}

func TestImportMembers_BudgetSpentPerCompany(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	w.budget.refuse = true
	_, err := w.run(t, w.adminActor(t), true, importRow("one@import.test", w.exec))
	var limited *bulkimport.RateLimitedError
	if !errors.As(err, &limited) || limited.RetryAfter != 3*time.Second {
		t.Fatalf("err = %v, want RateLimitedError", err)
	}
	if !slices.Equal(w.budget.keys, []string{"bulk-import:" + awTenant.String()}) {
		t.Errorf("budget keys = %v", w.budget.keys)
	}
	if w.reads != 0 || w.uows != 0 {
		t.Errorf("reads %d, units of work %d after a refused budget", w.reads, w.uows)
	}
}

func TestImportMembers_ManagerReportsCountExistingManagersOnly(t *testing.T) {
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
	ev := w.eventsOf("identity.members_imported.v1")[0].event.(integrationevents.MembersImportedV1)
	want := []integrationevents.ManagerReportCount{{ManagerMembershipID: uuid.MustParse(m.ID().String()), Count: 2}}
	if !slices.Equal(ev.ManagerReports, want) {
		t.Errorf("manager reports = %+v, want %+v", ev.ManagerReports, want)
	}
	if len(w.history.All()) != 3 {
		t.Errorf("history rows = %d, want 3", len(w.history.All()))
	}
}

// Only an Active manager is told (Task 6's summary): a switched-off manager, and a manager the
// same import created Inactive in an earlier chunk, take their reports without a ManagerReports
// entry; an Active manager in the same chunk still gets one.
func TestImportMembers_ManagerReportsSkipInactiveManagers(t *testing.T) {
	t.Parallel()
	w := newImportWorld(t)
	active := w.withEmail(t, w.member(t, w.manager), "active.manager@import.test")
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
	events := w.eventsOf("identity.members_imported.v1")
	ev := events[len(events)-1].event.(integrationevents.MembersImportedV1)
	want := []integrationevents.ManagerReportCount{{ManagerMembershipID: uuid.MustParse(active.ID().String()), Count: 1}}
	if !slices.Equal(ev.ManagerReports, want) {
		t.Errorf("manager reports = %+v, want only the Active manager %+v", ev.ManagerReports, want)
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
				if err := w.members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(w.next)), PersonID: staff.ID(),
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
const importPlatform = tenant.ID("55555555-5555-5555-5555-555555555555")

// actorAsWithin is actorAs knowing the platform tenant (production actors always do: authn
// resolves it from the database).
func actorAsWithin(t *testing.T, id membership.ID, platform tenant.ID, rank authority.Rank, perms ...string) authority.Actor {
	t.Helper()
	r := rank.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: id, TenantID: awTenant, Rank: &r, EffectivePermissions: perms,
		MayManageRoles: true, PlatformTenantID: platform})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	return a
}
