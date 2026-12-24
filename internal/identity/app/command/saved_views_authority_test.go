package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview/savedviewtest"
)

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
