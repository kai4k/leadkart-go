//go:build integration

//
// SQL-CONTRACT COVERAGE (plan 2026-12-07, Plan 2 Task 2): the bulk import's writes. Credential-less
// persons and imported Inactive memberships round-trip (password_hash NULL, import_id, roles,
// manager); a chunk is ONE INSERT per table whatever its size (unnest, never COPY); the duplicate
// lookup is confined to one tenant by its own predicate even under the platform scope; the
// active-tenants read counts Active memberships only; a person already in the tenant refuses the
// whole batch; the members list narrows by import.
// arch-test:no-timeout-needed — a handful of statements per test on t.Context().
//
// SQL-CONTRACT COVERAGE (plan 2026-12-07, Plan 2 Task 2): the bulk import's writes. Credential-less
// persons and imported Inactive memberships round-trip (password_hash NULL, import_id, roles,
// manager); a chunk is ONE INSERT per table whatever its size (unnest, never COPY); the duplicate
// lookup is confined to one tenant by its own predicate even under the platform scope; the
// active-tenants read counts Active memberships only; a person already in the tenant refuses the
// whole batch; the members list narrows by import.

package adapters_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// importRig is the repositories of one pool, a tenant and a role in it.
type importRig struct {
	pool    *pgxpool.Pool
	tx      *pg.Transactor
	persons *adapters.PersonRepository
	members *adapters.MembershipRepository
	history *adapters.ReportingHistoryPG
	tenants *adapters.TenantRepository
	tn      tenancy.ID
	role    role.ID
}

func newImportRig(t *testing.T, pool *pgxpool.Pool) importRig {
	t.Helper()
	tx := pg.NewTransactor(pool)
	r := importRig{
		pool: pool, tx: tx,
		persons: adapters.NewPersonRepository(pool, tx), members: adapters.NewMembershipRepository(pool, tx),
		history: adapters.NewReportingHistoryPG(pool, tx), tenants: adapters.NewTenantRepository(pool, tx),
	}
	r.tn = seedTenant(t, r.tenants).ID()
	r.role = r.seedRole(t, r.tn, "Imported Role")
	return r
}

func ctxOf(t *testing.T, tn tenancy.ID) context.Context {
	t.Helper()
	return tenancy.WithID(t.Context(), tenancy.ID(tn.String()))
}

func (r importRig) seedRole(t *testing.T, tn tenancy.ID, name string) role.ID {
	t.Helper()
	ro, err := role.NewWithPermissions(role.ID(ids.NewV7().String()), tn, name, false, 40, false,
		[]*permission.Permission{permission.FromConstant(permission.IdentityPermissions.Users.View)}, testNow)
	require.NoError(t, err)
	require.NoError(t, adapters.NewRoleRepository(r.pool, r.tx).Add(ctxOf(t, tn), ro))
	return ro.ID()
}

// awaiting builds n credential-less persons with fresh emails.
func awaiting(t *testing.T, n int) []*person.Person {
	t.Helper()
	out := make([]*person.Person, 0, n)
	for i := range n {
		addr, err := email.New(fmt.Sprintf("imp-%d-%s@example.test", i, ids.NewV7().String()))
		require.NoError(t, err)
		p, err := person.NewAwaitingActivation(person.ID(ids.NewV7().String()), addr, "Imported", fmt.Sprintf("Person %d", i), testNow)
		require.NoError(t, err)
		out = append(out, p)
	}
	return out
}

// imported builds one imported membership per person in tn; manager(i) names the row index
// person i reports to (-1: none).
func imported(t *testing.T, tn tenancy.ID, importID string, ps []*person.Person, roles []role.ID, manager func(i int) int) []*membership.Membership {
	t.Helper()
	mids := make([]memberid.ID, len(ps))
	for i := range ps {
		mids[i] = memberid.ID(ids.NewV7().String())
	}
	out := make([]*membership.Membership, 0, len(ps))
	for i, p := range ps {
		in := membership.ImportedMember{ID: mids[i], PersonID: p.ID(), TenantID: tn, ImportID: importID, RoleIDs: roles}
		if j := manager(i); j >= 0 {
			in.ReportsTo = mids[j]
		}
		m, err := membership.NewImported(in, testNow)
		require.NoError(t, err)
		out = append(out, m)
	}
	return out
}

// historyOf is the first reporting-line row of each membership that has a manager.
func historyOf(tn tenancy.ID, ms []*membership.Membership, batch string) []membership.ReportingChange {
	var out []membership.ReportingChange
	for _, m := range ms {
		if m.ReportsTo().IsZero() {
			continue
		}
		out = append(out, membership.ReportingChange{TenantID: tn, MembershipID: m.ID(), ManagerID: m.ReportsTo(), Reason: "imported", BatchID: batch, ChangedAt: testNow})
	}
	return out
}

// writeChunk is what the import handler does for a committed chunk: one platform-scoped unit of
// work, persons, then memberships, then the reporting-line rows.
func (r importRig) writeChunk(t *testing.T, ps []*person.Person, ms []*membership.Membership, hist []membership.ReportingChange) error {
	t.Helper()
	return r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		if err := r.persons.AddMany(ctx, ps); err != nil {
			return err
		}
		if err := r.members.AddMany(ctx, r.tn, ms); err != nil {
			return err
		}
		return r.history.Append(ctx, hist...)
	})
}

// TestImportWrites shares one database between its cases, which run one at a time and seed what they read.
func TestImportWrites(t *testing.T) {
	t.Parallel()
	repoFixture(t)                                 // holds the database from the first case to the last
	t.Run("AddManyRoundTrip", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newImportRig(t, repoFixture(t))
		role2 := r.seedRole(t, r.tn, "Second Imported Role")
		imp := ids.NewV7().String()
		ps := awaiting(t, 3)
		ms := imported(t, r.tn, imp, ps, []role.ID{r.role, role2}, func(i int) int {
			if i == 2 {
				return 0 // one manager edge, inside the chunk
			}
			return -1
		})
		require.NoError(t, r.writeChunk(t, ps, ms, historyOf(r.tn, ms, imp)))

		ctx := ctxOf(t, r.tn)
		logins := adapters.NewLoginRepository(r.pool, r.tx)
		for i, want := range ms {
			got, err := r.members.GetByID(ctx, r.tn, want.ID())
			require.NoError(t, err)
			require.Equal(t, membership.StatusInactive, got.Status())
			require.Equal(t, imp, got.ImportID())
			require.ElementsMatch(t, []role.ID{r.role, role2}, got.RoleAssignments())
			require.Equal(t, want.ReportsTo(), got.ReportsTo(), "row %d", i)

			// ADR 0079 amendment: an imported member has no login (no membership_logins row) until
			// activation issues one; the person is active (an eligible reporting manager).
			_, err = logins.GetByID(t.Context(), want.ID())
			require.ErrorIs(t, err, login.ErrNotFound)
			p, err := r.persons.GetByID(t.Context(), ps[i].ID())
			require.NoError(t, err)
			require.True(t, p.IsActive())
		}
		rows, err := r.history.ListForMember(ctx, r.tn, ms[2].ID(), pagination.FirstPageSortValue(), pagination.FirstPageID, 10)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, ms[0].ID(), rows[0].ManagerID)
		require.Equal(t, imp, rows[0].BatchID)

		// Activation issues the credential: the membership's login is written with the issued hash
		// (Plan 1 Task 5 writes it through UpdateByID, the path exercised here).
		hash, err := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaA")
		require.NoError(t, err)
		require.NoError(t, logins.UpdateByID(t.Context(), login.OwnerOf(ms[0]), func(l *login.Login) (bool, error) {
			return true, l.IssueInitialPassword(hash, person.NewSecurityStamp(ids.NewV7()), "", testNow.Add(72*time.Hour), testNow)
		}))
		l, err := logins.GetByID(t.Context(), ms[0].ID())
		require.NoError(t, err)
		require.True(t, l.HasCredential())
		require.Equal(t, hash, l.PasswordHash())
		require.True(t, l.MustChangePassword())
	})
	t.Run("AddManyIsOneStatementPerTable", func(t *testing.T) { // arch-test:serial shares the parent's database
		cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
		require.NoError(t, err)
		counter := pgtest.NewQueryCounter()
		cfg.ConnConfig.Tracer = counter
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		require.NoError(t, err)
		t.Cleanup(pool.Close)

		r := newImportRig(t, pool)
		imp := ids.NewV7().String()
		ps := awaiting(t, 300)
		ms := imported(t, r.tn, imp, ps, []role.ID{r.role}, func(i int) int {
			if i == 0 {
				return -1
			}
			return 0 // everyone else reports to the first row
		})
		counter.Reset()

		require.NoError(t, r.writeChunk(t, ps, ms, historyOf(r.tn, ms, imp)))

		got := counter.Matching("Insert")
		require.Equal(t, map[string]int{"InsertPersons": 1, "InsertMemberships": 1, "InsertRoleAssignments": 1, "InsertReportingLineHistory": 1}, got)

		// Every row landed.
		ctx := ctxOf(t, r.tn)
		stored, err := r.persons.GetByIDs(t.Context(), personIDs(ps))
		require.NoError(t, err)
		require.Len(t, stored, 300)
		page, err := r.members.ListForTenantPageFiltered(ctx, r.tn, membership.ListFilter{Status: membership.FilterAll, ImportID: imp},
			"", 301)
		require.NoError(t, err)
		require.Len(t, page, 300)
		history := 0
		for _, m := range page {
			require.Equal(t, []role.ID{r.role}, m.RoleAssignments())
			rows, err := r.history.ListForMember(ctx, r.tn, m.ID(), pagination.FirstPageSortValue(), pagination.FirstPageID, 2)
			require.NoError(t, err)
			history += len(rows)
		}
		require.Equal(t, 299, history)
	})
	// Pre-flight F16: the import's unit of work is platform-scoped (row-level security bypassed), so
	// the duplicate lookup's tenant confinement is its own tenant_id predicate.
	t.Run("ListByEmailsInTenantOnly", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newImportRig(t, repoFixture(t))
		other := seedTenant(t, r.tenants).ID()
		ps := awaiting(t, 2)
		require.NoError(t, r.persons.AddMany(t.Context(), ps))
		shared, onlyB := ps[0], ps[1]
		ms := imported(t, r.tn, ids.NewV7().String(), []*person.Person{shared}, nil, func(int) int { return -1 })
		require.NoError(t, r.members.AddMany(ctxOf(t, r.tn), r.tn, ms))
		for _, p := range []*person.Person{shared, onlyB} {
			mb, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), other, memberid.ID(""), testNow)
			require.NoError(t, err)
			require.NoError(t, r.members.Add(ctxOf(t, other), mb))
		}
		stranger, err := email.New("nobody-" + ids.NewV7().String() + "@example.test")
		require.NoError(t, err)
		asked := []email.Address{shared.Email(), onlyB.Email(), stranger}

		var underPlatform []membership.MemberByEmail
		require.NoError(t, r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			var lerr error
			underPlatform, lerr = r.members.ListByEmails(ctx, r.tn, asked)
			return lerr
		}))
		require.Len(t, underPlatform, 1, "a platform-scope read returns only tenant A's member")
		require.Equal(t, shared.Email(), underPlatform[0].Email)
		require.Equal(t, ms[0].ID(), underPlatform[0].Membership.ID())
		require.Equal(t, r.tn, underPlatform[0].Membership.TenantID())

		alone, err := r.members.ListByEmails(ctxOf(t, r.tn), r.tn, asked)
		require.NoError(t, err)
		require.Len(t, alone, 1)
		require.Equal(t, ms[0].ID(), alone[0].Membership.ID())

		fromB, err := r.members.ListByEmails(ctxOf(t, other), other, asked)
		require.NoError(t, err)
		require.Len(t, fromB, 2)
	})
	// Owner decision 2026-12-08: each person's CURRENT memberships (Active and Inactive, never Left),
	// with their status, ordered by tenant: the import's staff refusal and person_existed warning.
	t.Run("ListCurrentRefsForPersons", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newImportRig(t, repoFixture(t))
		tnB, tnC, tnD := seedTenant(t, r.tenants).ID(), seedTenant(t, r.tenants).ID(), seedTenant(t, r.tenants).ID()
		ps := awaiting(t, 2)
		require.NoError(t, r.persons.AddMany(t.Context(), ps))
		x, nowhere := ps[0], ps[1]
		var want []membership.Ref
		for _, c := range []struct {
			tn    tenancy.ID
			state func(*membership.Membership) error
		}{
			{tnB, func(*membership.Membership) error { return nil }},
			{tnC, func(m *membership.Membership) error { return m.SwitchOff("switched off", testNow) }},
			{tnD, func(m *membership.Membership) error { return m.MarkLeft("left", membership.HandoverPlan{}, testNow) }},
		} {
			m, err := membership.New(memberid.ID(ids.NewV7().String()), x.ID(), c.tn, memberid.ID(""), testNow)
			require.NoError(t, err)
			require.NoError(t, c.state(m))
			require.NoError(t, r.members.Add(ctxOf(t, c.tn), m))
			if m.Status().IsCurrent() {
				want = append(want, membership.RefOf(m))
			}
		}
		slices.SortFunc(want, func(a, b membership.Ref) int { return strings.Compare(a.TenantID.String(), b.TenantID.String()) })
		wantMap := map[person.ID][]membership.Ref{x.ID(): want}

		got, err := r.members.ListCurrentRefsForPersons(t.Context(), []person.ID{x.ID(), nowhere.ID()})
		require.NoError(t, err)
		require.Equal(t, wantMap, got)

		// The import's platform-scoped unit of work: the same answer on the caller's transaction.
		require.NoError(t, r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			inTx, err := r.members.ListCurrentRefsForPersons(ctx, []person.ID{x.ID(), nowhere.ID()})
			require.NoError(t, err)
			require.Equal(t, wantMap, inTx)
			return nil
		}))
		// A tenant-scoped unit of work would confine the read to one tenant: refused, not answered.
		err = r.tx.WithinTx(ctxOf(t, r.tn), pg.TxScopeTenant, func(ctx context.Context) error {
			_, err := r.members.ListCurrentRefsForPersons(ctx, []person.ID{x.ID()})
			return err
		})
		require.ErrorIs(t, err, pg.ErrJoinNotPlatformTx)
		got, err = r.members.ListCurrentRefsForPersons(t.Context(), nil)
		require.NoError(t, err)
		require.Empty(t, got)
	})
	t.Run("AlreadyMemberViolation", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newImportRig(t, repoFixture(t))
		ps := awaiting(t, 2)
		require.NoError(t, r.persons.AddMany(t.Context(), ps))
		member, newcomer := ps[0], ps[1]
		existing, err := membership.New(memberid.ID(ids.NewV7().String()), member.ID(), r.tn, memberid.ID(""), testNow)
		require.NoError(t, err)
		require.NoError(t, existing.SwitchOff("switched off", testNow)) // any status is a member
		require.NoError(t, r.members.Add(ctxOf(t, r.tn), existing))

		imp := ids.NewV7().String()
		ms := imported(t, r.tn, imp, []*person.Person{newcomer, member}, []role.ID{r.role}, func(int) int { return -1 })
		err = r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			return r.members.AddMany(ctx, r.tn, ms)
		})
		require.ErrorIs(t, err, membership.ErrAlreadyMember)

		_, err = r.members.GetByID(ctxOf(t, r.tn), r.tn, ms[0].ID())
		require.ErrorIs(t, err, membership.ErrNotFound, "the newcomer's membership was written")
		page, err := r.members.ListForTenantPageFiltered(ctxOf(t, r.tn), r.tn, membership.ListFilter{Status: membership.FilterAll, ImportID: imp},
			"", 10)
		require.NoError(t, err)
		require.Empty(t, page)

		// The persons write refuses a held email the same way: nothing of the batch is written.
		fresh := awaiting(t, 1)
		clash, err := person.NewAwaitingActivation(person.ID(ids.NewV7().String()), member.Email(), "Same", "Email", testNow)
		require.NoError(t, err)
		err = r.persons.AddMany(t.Context(), []*person.Person{fresh[0], clash})
		require.ErrorIs(t, err, person.ErrEmailTaken)
		_, err = r.persons.GetByID(t.Context(), fresh[0].ID())
		require.ErrorIs(t, err, person.ErrNotFound)
	})
	// Review M4: AddMany writes the row, its roles and its manager only; a membership carrying a
	// profile or permission overrides (events already drained) is refused, never silently cut down.
	t.Run("AddManyRefusesWhatItWouldDrop", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newImportRig(t, repoFixture(t))
		leads := permission.FromConstant(permission.IdentityPermissions.Crm.Leads.Read)
		for name, carry := range map[string]func(m *membership.Membership) error{
			"a profile": func(m *membership.Membership) error { return m.UpdateProfile("Area Manager", "Sales", "", testNow) },
			"a grant":   func(m *membership.Membership) error { return m.GrantPermission(leads, time.Time{}, testNow) },
			"a revoke":  func(m *membership.Membership) error { return m.RevokePermission(leads, testNow) },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ps := awaiting(t, 2)
				require.NoError(t, r.persons.AddMany(t.Context(), ps))
				ms := imported(t, r.tn, ids.NewV7().String(), ps, []role.ID{r.role}, func(int) int { return -1 })
				require.NoError(t, carry(ms[1]))
				ms[1].PullEvents()
				err := r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
					return r.members.AddMany(ctx, r.tn, ms)
				})
				require.ErrorContains(t, err, "this path would lose")
				_, err = r.members.GetByID(ctxOf(t, r.tn), r.tn, ms[0].ID())
				require.ErrorIs(t, err, membership.ErrNotFound, "a membership of the refused batch was written")
			})
		}
	})
	t.Run("ImportIDFilter", func(t *testing.T) { // arch-test:serial shares the parent's database
		r := newImportRig(t, repoFixture(t))
		imp, otherImp := ids.NewV7().String(), ids.NewV7().String()
		ps := awaiting(t, 5)
		require.NoError(t, r.persons.AddMany(t.Context(), ps))
		mine := imported(t, r.tn, imp, ps[:3], nil, func(int) int { return -1 })
		theirs := imported(t, r.tn, otherImp, ps[3:4], nil, func(int) int { return -1 })
		require.NoError(t, r.members.AddMany(ctxOf(t, r.tn), r.tn, append(slices.Clone(mine), theirs...)))
		byHand, err := membership.New(memberid.ID(ids.NewV7().String()), ps[4].ID(), r.tn, memberid.ID(""), testNow)
		require.NoError(t, err)
		require.NoError(t, r.members.Add(ctxOf(t, r.tn), byHand))

		page, err := r.members.ListForTenantPageFiltered(ctxOf(t, r.tn), r.tn, membership.ListFilter{Status: membership.FilterAll, ImportID: imp},
			"", 50)
		require.NoError(t, err)
		got := make([]memberid.ID, 0, len(page))
		for _, m := range page {
			got = append(got, m.ID())
		}
		require.ElementsMatch(t, []memberid.ID{mine[0].ID(), mine[1].ID(), mine[2].ID()}, got)
	})
}

func personIDs(ps []*person.Person) []person.ID {
	out := make([]person.ID, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.ID())
	}
	return out
}
