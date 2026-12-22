//go:build integration

// arch-test:no-timeout-needed — every test uses the shared pgtest container; the package-level test
// timeout bounds execution and every statement carries the test's context.
//
// arch-test:raw-sql-reason — sets a member's reports_to and status, and seeds views in bulk for the
// plan gate, as the schema owner.
//
// SQL-CONTRACT COVERAGE (ADR 0062): the saved view repositories and their handlers against a real
// database: own and team views up the reporting chain, a creator who left, one default per list and
// the plan of the list read.
package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const savedViewList = "identity.permission_requests"

type viewWorld struct {
	treeWorld
	ctx      context.Context
	company  tenant.ID
	commands command.SavedViewCommands
	list     query.SavedViewsHandler
}

func newViewWorld(t *testing.T) viewWorld {
	t.Helper()
	w := newTreeWorld(t)
	tx := pg.NewTransactor(w.pool)
	views := adapters.NewSavedViewRepository(tx)
	lists := func() (savedview.Lists, error) {
		return savedview.Lists{savedViewList: {PageKeys: []string{"requester"}}}, nil
	}
	now := func() time.Time { return time.Now().UTC() }
	newID := func() savedview.ID { return savedview.ID(ids.NewV7().String()) }
	return viewWorld{
		treeWorld: w,
		ctx:       tenancy.WithID(t.Context(), tenancy.ID(w.owner.TenantID)),
		company:   tenant.ID(w.owner.TenantID),
		commands:  command.NewSavedViewCommands(tx, views, views, views.Defaults(), w.reader, lists, newID, now),
		list:      query.NewSavedViewsHandler(views, views.Defaults(), w.reader, lists),
	}
}

func (w viewWorld) save(t *testing.T, by, name, visibility string) savedview.ID {
	t.Helper()
	id, err := w.commands.Create(w.ctx, command.CreateSavedViewCommand{
		TenantID: w.company, Actor: membership.ID(by), ListKey: savedViewList, Name: name,
		Visibility: visibility, Payload: []byte(`{"v":1,"layout":"list"}`),
	})
	require.NoError(t, err)
	return id
}

// seen is the names by opens the list with, a "*" on the default one.
func (w viewWorld) seen(t *testing.T, by string) []string {
	t.Helper()
	items, err := w.list.Handle(w.ctx, query.SavedViewsQuery{TenantID: w.company, Viewer: membership.ID(by), ListKey: savedViewList})
	require.NoError(t, err)
	names := []string{}
	for _, it := range items {
		name := it.Name
		if it.IsDefault {
			name += "*"
		}
		names = append(names, name)
	}
	return names
}

func (w viewWorld) choose(by string, view savedview.ID) error {
	return w.commands.SetDefault(w.ctx, command.SetDefaultSavedViewCommand{
		TenantID: w.company, Actor: membership.ID(by), ListKey: savedViewList, ViewID: view,
	})
}

func TestSavedViews_MineAndTeam(t *testing.T) {
	w := newViewWorld(t)
	head, rep, peer := w.member(t, "head"), w.member(t, "rep"), w.member(t, "peer")
	w.reportsTo(t, head, w.owner.MembershipID)
	w.reportsTo(t, rep, head)
	w.reportsTo(t, peer, w.owner.MembershipID)

	w.save(t, w.owner.MembershipID, "Owner team", "team")
	w.save(t, w.owner.MembershipID, "Owner private", "private")
	headTeam := w.save(t, head, "b head team", "team")
	w.save(t, rep, "a mine", "private")
	w.save(t, peer, "Peer team", "team")

	require.Equal(t, []string{"a mine", "b head team", "Owner team"}, w.seen(t, rep))
	require.Equal(t, []string{"b head team", "Owner team"}, w.seen(t, head))
	require.Equal(t, []string{"Owner team", "Peer team"}, w.seen(t, peer))
	require.Equal(t, []string{}, w.seen(t, ""))

	// only the owner changes a view; a company admin may archive it
	name := "renamed"
	err := w.commands.Update(w.ctx, command.UpdateSavedViewCommand{TenantID: w.company, Actor: membership.ID(rep), ViewID: headTeam, Name: &name})
	require.ErrorIs(t, err, savedview.ErrNotFound)
	err = w.commands.Archive(w.ctx, command.ArchiveSavedViewCommand{TenantID: w.company, Actor: membership.ID(rep), ViewID: headTeam})
	require.ErrorIs(t, err, savedview.ErrNotFound)

	hidden := "private"
	require.NoError(t, w.commands.Update(w.ctx, command.UpdateSavedViewCommand{
		TenantID: w.company, Actor: membership.ID(head), ViewID: headTeam, Name: &name, Visibility: &hidden}))
	require.Equal(t, []string{"a mine", "Owner team"}, w.seen(t, rep))

	admin := command.ArchiveSavedViewCommand{TenantID: w.company, Actor: membership.ID(w.owner.MembershipID), ViewID: headTeam, ActorIsAdmin: true}
	require.NoError(t, w.commands.Archive(w.ctx, admin))
	require.NoError(t, w.commands.Archive(w.ctx, admin), "archiving twice succeeds")
	require.Equal(t, []string{"Owner team"}, w.seen(t, head))
}

func TestSavedViews_TeamViewOutlivesTheCreator(t *testing.T) {
	w := newViewWorld(t)
	head, rep := w.member(t, "head"), w.member(t, "rep")
	w.reportsTo(t, head, w.owner.MembershipID)
	w.reportsTo(t, rep, head)
	w.save(t, head, "Head team", "team")

	w.leave(t, head)

	require.Equal(t, []string{"Head team"}, w.seen(t, rep))
}

func TestSavedViews_OneDefaultPerList(t *testing.T) {
	w := newViewWorld(t)
	rep := w.member(t, "rep")
	w.reportsTo(t, rep, w.owner.MembershipID)
	one, two := w.save(t, rep, "one", "private"), w.save(t, rep, "two", "private")
	foreign := w.save(t, w.owner.MembershipID, "owner private", "private")

	require.NoError(t, w.choose(rep, one))
	require.Equal(t, []string{"one*", "two"}, w.seen(t, rep))
	require.NoError(t, w.choose(rep, two))
	require.Equal(t, []string{"one", "two*"}, w.seen(t, rep))
	require.ErrorIs(t, w.choose(rep, foreign), savedview.ErrNotFound)
	require.NoError(t, w.choose(rep, ""))
	require.Equal(t, []string{"one", "two"}, w.seen(t, rep))

	for range savedview.MaxLivePerList - 2 {
		w.save(t, rep, "more "+ids.NewV7().String(), "private")
	}
	_, err := w.commands.Create(w.ctx, command.CreateSavedViewCommand{
		TenantID: w.company, Actor: membership.ID(rep), ListKey: savedViewList, Name: "over",
		Visibility: "private", Payload: []byte(`{"v":1,"layout":"list"}`),
	})
	require.True(t, errors.Is(err, savedview.ErrTooManyViews), "got %v", err)
}

func TestSavedViews_ListReadWalksTheOwnerIndex(t *testing.T) {
	w := newViewWorld(t)
	// the rows, their pages and their statistics go back: 20,000 views of one company would price every
	// later read of this table, and the gate plans on the compact table it seeded
	sharedPG.GiveBack(t, pgtest.Rows{Table: "identity.saved_views", Where: "tenant_id = $1::uuid", Args: []any{w.owner.TenantID}})
	mine := w.owner.MembershipID
	w.mustOwnerExec(t, `INSERT INTO identity.saved_views
		(id, tenant_id, created_by_membership_id, list_key, name, visibility, payload, created_at, updated_at)
		SELECT gen_random_uuid(), $1::uuid, CASE WHEN g <= 40 THEN $2::uuid ELSE gen_random_uuid() END,
		       $3, 'v' || g, 'private', '{}', now(), now()
		FROM generate_series(1, 20000) g`, w.owner.TenantID, mine, savedViewList)
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	pgtest.Analyze(t, owner, "identity.saved_views")

	pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{{
		Name: "visible", Statement: pgtest.ShippedStatement(t, "sql/saved_views.sql", "ListVisibleSavedViews"),
		Named:  map[string]any{"tenant_id": w.owner.TenantID, "owner_ids": []string{mine}, "list_key": savedViewList, "owner_id": mine},
		Tenant: w.owner.TenantID, Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic},
		WantIndexes: []string{"uq_identity_saved_views_tenant_owner_list_name"}, MinRows: 40,
	}})
}

func TestSavedViews_StorageHoldsOneNamePerListAndTheDefaultInItsCompany(t *testing.T) {
	w := newViewWorld(t)
	rep := w.member(t, "rep")
	one := w.save(t, rep, "Hot leads", "private")
	two := w.save(t, rep, "Other", "private")

	_, err := w.commands.Create(w.ctx, command.CreateSavedViewCommand{
		TenantID: w.company, Actor: membership.ID(rep), ListKey: savedViewList, Name: "hot LEADS",
		Visibility: "private", Payload: []byte(`{"v":1,"layout":"list"}`),
	})
	require.ErrorIs(t, err, savedview.ErrNameTaken)
	name := "HOT LEADS"
	rename := command.UpdateSavedViewCommand{TenantID: w.company, Actor: membership.ID(rep), ViewID: two, Name: &name}
	require.ErrorIs(t, w.commands.Update(w.ctx, rename), savedview.ErrNameTaken)
	require.NoError(t, w.commands.Archive(w.ctx, command.ArchiveSavedViewCommand{TenantID: w.company, Actor: membership.ID(rep), ViewID: one}))
	require.NoError(t, w.commands.Update(w.ctx, rename), "an archived view's name is free")

	// a default names a view of its own company
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	_, err = owner.Exec(t.Context(), `INSERT INTO identity.saved_view_defaults
		(tenant_id, created_by_membership_id, list_key, view_id, updated_at)
		VALUES (gen_random_uuid(), gen_random_uuid(), $1, $2, now())`, savedViewList, two.String())
	require.ErrorContains(t, err, "foreign key")
}
