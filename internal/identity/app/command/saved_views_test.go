package command_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview/savedviewtest"
)

const savedViewMember = "0190a000-0000-7000-8000-0000000000a1"

type fakeManagerChain []hierarchy.Node

func (f fakeManagerChain) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return f, nil
}

func savedViewCommands(views *savedviewtest.FakeRepository, defaults *savedviewtest.FakeDefaultRepository) command.SavedViewCommands {
	lists := func() (savedview.Lists, error) {
		return savedview.Lists{"identity.permission_requests": {
			URL: map[string]savedview.ValueAccepter{
				"created_from": listquery.Date(), "created_to": listquery.Date(),
				"status": listquery.Enum("open", "closed"), "exclusive": listquery.Bool(),
				"expiring_within_days": listquery.Number(0, 36500), "supplier_id": listquery.ID(),
			}, PageKeys: []string{"requester"}, Sorts: []string{"created:asc", "created:desc"},
		}}, nil
	}
	return command.NewSavedViewCommands(fakeUoW{}, views, views, defaults, fakeManagerChain(nil), lists,
		newSavedViewID(), func() time.Time { return time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC) })
}

// newSavedViewID numbers the views v1, v2 and on.
func newSavedViewID() func() savedview.ID {
	n := 0
	return func() savedview.ID {
		n++
		return savedview.ID("v" + strconv.Itoa(n))
	}
}

func createSavedView(payload string) command.CreateSavedViewCommand {
	return command.CreateSavedViewCommand{
		TenantID: "t1", Actor: "m1", ListKey: "identity.permission_requests", Name: "Mine",
		Visibility: "private", Payload: []byte(payload),
	}
}

func TestSavedViews_PageHoldsOnlyDeclaredMemberKeys(t *testing.T) {
	t.Parallel()
	ok := []string{
		`{"v":1,"layout":"list","page":{"requester":"` + savedViewMember + `"}}`,
		`{"v":1,"layout":"list","url":{"status":["open","closed"],"exclusive":"true","expiring_within_days":"30","supplier_id":"` + savedViewMember + `"}}`,
		`{"v":1,"layout":"register","sort":"created:desc","url":{"created_from":["2026-01-01","2026-02-01"]},"page":{"requester":["` + savedViewMember + `"]},"columns":["name","created_at"]}`,
	}
	for _, raw := range ok {
		views := &savedviewtest.FakeRepository{}
		if _, err := savedViewCommands(views, &savedviewtest.FakeDefaultRepository{}).Create(t.Context(), createSavedView(raw)); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got := canonicalJSON(t, views.Views[0].Payload()); got != canonicalJSON(t, []byte(raw)) {
			t.Errorf("stored %s, sent %s", got, raw)
		}
	}
	bad := []string{
		`nope`,
		`{"v":1,"layout":"list"}{}`,
		`{"v":1,"layout":"list","x":1}`,
		`{"v":1,"layout":"list","url":{"a":1}}`,
		`{"v":1,"layout":"list","url":{"a":null}}`,
		`{"v":1,"layout":"list","page":{"phone":"` + savedViewMember + `"}}`,
		`{"v":1,"layout":"list","page":{"requester":"9876543210"}}`,
		`{"v":1,"layout":"list","page":{"requester":["` + savedViewMember + `","Ravi"]}}`,
		`{"v":1,"layout":"list","page":{"requester":"0190A000-0000-7000-8000-0000000000A1"}}`,
		`{"v":1,"layout":"list","page":{"requester":null}}`,
		`{"v":1,"layout":"list","url":{"status":"reopened"}}`,
		`{"v":1,"layout":"list","url":{"status":"call Ravi on 9876543210"}}`,
		`{"v":1,"layout":"list","url":{"status":["open","9876543210"]}}`,
		`{"v":1,"layout":"list","url":{"created_from":"9876543210"}}`,
		`{"v":1,"layout":"list","url":{"created_from":"2026-13-01"}}`,
		`{"v":1,"layout":"list","url":{"exclusive":"yes"}}`,
		`{"v":1,"layout":"list","url":{"expiring_within_days":"9876543210"}}`,
		`{"v":1,"layout":"list","url":{"expiring_within_days":"030"}}`,
		`{"v":1,"layout":"list","url":{"supplier_id":"Ravi Kumar"}}`,
		`{"v":1,"layout":"list","url":{"record_id":"` + savedViewMember + `"}}`,
		`{"v":1,"layout":"list","url":{"city":"9876543210"}}`,
		`{"v":1,"layout":"list","url":{"phone":"9876543210"}}`,
		`{"v":1,"layout":"list","url":{"requester":"` + savedViewMember + `"}}`,
		`{"v":1,"layout":"list","sort":"name:asc"}`,
		`{"v":1,"layout":"list","columns":["Ravi Kumar"]}`,
		`{"v":1,"layout":"list","columns":["9876543210"]}`,
		`{"v":1,"layout":"list","columns":["name","name"]}`,
		`{"v":1,"layout":"list","columns":["` + strings.Repeat("a", 61) + `"]}`,
		`{"v":1,"layout":"list","columns":[` + manyColumns(65) + `]}`,
	}
	for _, raw := range bad {
		views := &savedviewtest.FakeRepository{}
		_, err := savedViewCommands(views, &savedviewtest.FakeDefaultRepository{}).Create(t.Context(), createSavedView(raw))
		if !errors.Is(err, savedview.ErrInvalidPayload) || len(views.Views) != 0 {
			t.Errorf("%s: %v, stored %d", raw, err, len(views.Views))
		}
	}
}

func TestSavedViews_RefusedChangeStoresNothing(t *testing.T) {
	t.Parallel()
	views := &savedviewtest.FakeRepository{}
	commands := savedViewCommands(views, &savedviewtest.FakeDefaultRepository{})
	if _, err := commands.Create(t.Context(), createSavedView(`{"v":1,"layout":"list"}`)); err != nil {
		t.Fatalf("create: %v", err)
	}
	name, visibility := "renamed", "public"
	err := commands.Update(t.Context(), command.UpdateSavedViewCommand{
		TenantID: "t1", Actor: "m1", ViewID: "v1", Name: &name, Visibility: &visibility,
	})
	if !errors.Is(err, savedview.ErrInvalidVisibility) || views.Views[0].Name() != "Mine" {
		t.Fatalf("err %v, name %q", err, views.Views[0].Name())
	}
}

// manyColumns is n distinct column ids as JSON array members.
func manyColumns(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = `"c` + strconv.Itoa(i) + `"`
	}
	return strings.Join(out, ",")
}

// canonicalJSON renders raw with its keys in one order.
func canonicalJSON(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(out)
}

func TestSavedViews_OneLiveNamePerList(t *testing.T) {
	t.Parallel()
	views := &savedviewtest.FakeRepository{}
	commands := savedViewCommands(views, &savedviewtest.FakeDefaultRepository{})
	create := func(actor, name string) (savedview.ID, error) {
		c := createSavedView(`{"v":1,"layout":"list"}`)
		c.Actor, c.Name = memberid.ID(actor), name
		return commands.Create(t.Context(), c)
	}
	rename := func(id savedview.ID, name string) error {
		return commands.Update(t.Context(), command.UpdateSavedViewCommand{TenantID: "t1", Actor: "m1", ViewID: id, Name: &name})
	}
	mine, err := create("m1", "Hot leads")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := create("m1", "  hot LEADS "); !errors.Is(err, savedview.ErrNameTaken) {
		t.Errorf("same name again: %v", err)
	}
	if _, err := create("m2", "Hot leads"); err != nil {
		t.Errorf("another member's name: %v", err)
	}
	other, err := create("m1", "Other")
	if err != nil {
		t.Fatalf("create other: %v", err)
	}
	if err := rename(other, "HOT LEADS"); !errors.Is(err, savedview.ErrNameTaken) {
		t.Errorf("rename onto a live name: %v", err)
	}
	if err := rename(mine, "HOT leads"); err != nil {
		t.Errorf("rename to its own name: %v", err)
	}
	if err := commands.Archive(t.Context(), command.ArchiveSavedViewCommand{TenantID: "t1", Actor: "m1", ViewID: mine}); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if err := rename(other, "Hot leads"); err != nil {
		t.Errorf("an archived view's name is free: %v", err)
	}
}

// txSpy records each step of SetDefault that ran outside the transaction, and the steps run.
type txSpy struct{ steps []string }

func (s *txSpy) note(ctx context.Context, step string) {
	if !inGuardTx(ctx) {
		step += " outside tx"
	}
	s.steps = append(s.steps, step)
}

type txSpyViews struct {
	*savedviewtest.FakeRepository
	spy *txSpy
}

func (s txSpyViews) LockOwnerList(ctx context.Context, _ tenancy.ID, _ memberid.ID, _ string) error {
	s.spy.note(ctx, "lock")
	return nil
}

func (s txSpyViews) GetByID(ctx context.Context, tenantID tenancy.ID, id savedview.ID) (*savedview.View, error) {
	s.spy.note(ctx, "see")
	return s.FakeRepository.GetByID(ctx, tenantID, id)
}

type txSpyDefaults struct {
	*savedviewtest.FakeDefaultRepository
	spy *txSpy
}

func (s txSpyDefaults) Add(ctx context.Context, d *savedview.Default) error {
	s.spy.note(ctx, "add")
	return s.FakeDefaultRepository.Add(ctx, d)
}

func (s txSpyDefaults) GetByList(ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string) (*savedview.Default, error) {
	return s.FakeDefaultRepository.GetByList(ctx, tenantID, owner, listKey)
}

func (s txSpyDefaults) UpdateByKeys(
	ctx context.Context, tenantID tenancy.ID, owner memberid.ID, listKey string, mutator func(*savedview.Default) (bool, error),
) error {
	s.spy.note(ctx, "update")
	return s.FakeDefaultRepository.UpdateByKeys(ctx, tenantID, owner, listKey, mutator)
}

func TestSavedViews_DefaultIsChosenInOneLockedTransaction(t *testing.T) {
	t.Parallel()
	spy := &txSpy{}
	fake, defaults := &savedviewtest.FakeRepository{}, &savedviewtest.FakeDefaultRepository{}
	seed := savedViewCommands(fake, defaults)
	id, err := seed.Create(t.Context(), createSavedView(`{"v":1,"layout":"list"}`))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	lists := func() (savedview.Lists, error) { return savedview.Lists{"identity.permission_requests": {}}, nil }
	commands := command.NewSavedViewCommands(markingUoW{}, txSpyViews{fake, spy}, txSpyViews{fake, spy}, txSpyDefaults{defaults, spy},
		fakeManagerChain(nil), lists, newSavedViewID(), time.Now)
	err = commands.SetDefault(t.Context(), command.SetDefaultSavedViewCommand{
		TenantID: "t1", Actor: "m1", ListKey: "identity.permission_requests", ViewID: id,
	})
	if err != nil {
		t.Fatalf("set default: %v", err)
	}
	if want := []string{"lock", "see", "update", "add"}; !slices.Equal(spy.steps, want) {
		t.Errorf("steps %v, want %v", spy.steps, want)
	}
}

func TestSavedViews_OnlyTheOwnerChangesAndACompanyAdminMayArchive(t *testing.T) {
	t.Parallel()
	views, defaults := &savedviewtest.FakeRepository{}, &savedviewtest.FakeDefaultRepository{}
	commands := savedViewCommands(views, defaults)
	if _, err := commands.Create(t.Context(), createSavedView(`{"v":1,"layout":"list"}`)); err != nil {
		t.Fatalf("create: %v", err)
	}
	name := "renamed"
	other := command.UpdateSavedViewCommand{TenantID: "t1", Actor: "m2", ViewID: "v1", Name: &name}
	if err := commands.Update(t.Context(), other); !errors.Is(err, savedview.ErrNotFound) || views.Views[0].Name() != "Mine" {
		t.Errorf("another member's change: %v", err)
	}
	archive := command.ArchiveSavedViewCommand{TenantID: "t1", Actor: "m2", ViewID: "v1"}
	if err := commands.Archive(t.Context(), archive); !errors.Is(err, savedview.ErrNotFound) || views.Views[0].IsArchived() {
		t.Errorf("another member's archive: %v", err)
	}
	err := commands.SetDefault(t.Context(), command.SetDefaultSavedViewCommand{
		TenantID: "t1", Actor: "m2", ListKey: "identity.permission_requests", ViewID: "v1",
	})
	if !errors.Is(err, savedview.ErrNotFound) {
		t.Errorf("another member's private view as default: %v", err)
	}
	archive.ActorIsAdmin = true
	for range 2 { // archiving twice succeeds
		if err := commands.Archive(t.Context(), archive); err != nil || !views.Views[0].IsArchived() {
			t.Fatalf("admin archive: %v", err)
		}
	}
}
