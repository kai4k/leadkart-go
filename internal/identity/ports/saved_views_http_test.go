package ports

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview/savedviewtest"
)

type savedViewUoW struct{}

func (savedViewUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

type noManagers struct{}

func (noManagers) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return nil, nil
}

// Another member's view is archived only by a company admin: the port decides who that is.
func TestArchiveSavedView_OnlyTheTenantAdminPermissionMakesAnAdmin(t *testing.T) {
	t.Parallel()
	const tenant, viewID = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	views := &savedviewtest.FakeRepository{}
	lists := func() (savedview.Lists, error) { return savedview.Lists{"l": {}}, nil }
	commands := command.NewSavedViewCommands(savedViewUoW{}, views, views, &savedviewtest.FakeDefaultRepository{}, noManagers{}, lists,
		func() savedview.ID { return viewID }, time.Now)
	if _, err := commands.Create(t.Context(), command.CreateSavedViewCommand{
		TenantID: tenant, Actor: "owner", ListKey: "l", Name: "Team", Visibility: "team", Payload: []byte(`{"v":1,"layout":"list"}`),
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	h := handleArchiveSavedView(slog.New(slog.NewTextHandler(io.Discard, nil)), app.Application{Commands: app.Commands{SavedViews: commands}})
	archive := func(perms ...string) int {
		ctx := authn.WithClaims(tenancy.WithID(t.Context(), tenant), &jwt.Claims{
			RegisteredClaims: jwtv5.RegisteredClaims{Subject: viewID}, TenantID: tenant, MembershipID: memberid.ID("other").String(), Permissions: perms,
		})
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
		r.SetPathValue("viewId", viewID)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := archive(); code != http.StatusNotFound || views.Views[0].IsArchived() {
		t.Errorf("a member: %d, archived %v, want 404 and kept", code, views.Views[0].IsArchived())
	}
	if code := archive(permission.IdentityPermissions.Meta.TenantAdmin); code != http.StatusNoContent || !views.Views[0].IsArchived() {
		t.Errorf("a company admin: %d, archived %v, want 204", code, views.Views[0].IsArchived())
	}
}
