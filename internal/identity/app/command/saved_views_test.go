package command_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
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
			URLKeys: []string{"created_from", "created_to"}, PageKeys: []string{"requester"}, Sorts: []string{"created:asc", "created:desc"},
		}}, nil
	}
	return command.NewSavedViewCommands(fakeUoW{}, views, views, defaults, fakeManagerChain(nil), lists,
		func() savedview.ID { return "v1" }, func() time.Time { return time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC) })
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
		`{"v":1,"layout":"list","url":{"status":"open"}}`,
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
