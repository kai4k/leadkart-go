package query_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview/savedviewtest"
)

func TestSavedViewsHandler_OwnAndManagersTeamViews(t *testing.T) {
	t.Parallel()
	lists := savedview.Lists{"identity.permission_requests": {PageKeys: []string{"requester"}}}
	views := &savedviewtest.FakeRepository{}
	for _, v := range []struct{ id, owner, name, visibility string }{
		{"v1", "me", "b mine", "private"},
		{"v2", "boss", "A team", "team"},
		{"v3", "boss", "boss private", "private"},
		{"v4", "peer", "peer team", "team"},
	} {
		view, err := savedview.New(savedview.NewParams{
			ID: savedview.ID(v.id), TenantID: testTenantID, Owner: memberid.ID(v.owner), Lists: lists,
			ListKey: "identity.permission_requests", Name: v.name, Visibility: v.visibility,
			Payload: savedview.Payload{Version: 1, Layout: "list", JSON: []byte(`{}`)}, Now: time.Unix(1, 0),
		})
		if err != nil {
			t.Fatalf("new %s: %v", v.id, err)
		}
		if err := views.Add(t.Context(), view); err != nil {
			t.Fatalf("add %s: %v", v.id, err)
		}
	}
	h := query.NewSavedViewsHandler(views, &savedviewtest.FakeDefaultRepository{}, fixedAncestors([]hierarchy.Node{{ID: "boss"}}),
		func() (savedview.Lists, error) { return lists, nil })

	got, err := h.Handle(t.Context(), query.SavedViewsQuery{TenantID: testTenantID, Viewer: "me", ListKey: "identity.permission_requests"})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(got) != 2 || got[0].ID != "v2" || got[0].Mine || got[1].ID != "v1" || !got[1].Mine {
		t.Fatalf("got %+v", got)
	}
	if _, err := h.Handle(t.Context(), query.SavedViewsQuery{TenantID: testTenantID, Viewer: "me", ListKey: "x"}); !errors.Is(err, savedview.ErrUnknownList) {
		t.Errorf("unknown list: %v", err)
	}
	none, err := h.Handle(t.Context(), query.SavedViewsQuery{TenantID: testTenantID, ListKey: "identity.permission_requests"})
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("no membership: %v %v", none, err)
	}
}

// fixedAncestors is shared with saved_views_test.go.
type fixedAncestors []hierarchy.Node

func (f fixedAncestors) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return f, nil
}
