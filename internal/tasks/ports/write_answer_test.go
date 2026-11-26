package ports

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

// ADR 0074 for Tasks: a work-item write answers the body GET returns to a caller who
// may read it; 204 to one who may not; 204 (never an error) when the follow-up read
// fails after the write committed.

type failingItems struct{ workitem.Repository }

func (failingItems) GetByID(context.Context, tenant.ID, workitem.ID) (*workitem.WorkItem, error) {
	return nil, errors.New("read side down")
}

func writeAnswerRequest(t *testing.T, tid, member string, perms ...string) *http.Request {
	t.Helper()
	c := &jwt.Claims{MembershipID: member, TenantID: tid, TenantSlug: "acme", Permissions: perms}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	return httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody)
}

func TestWriteWorkItemResult_TheGETBodyThe204AndTheReadFailure(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	read := permission.IdentityPermissions.Tasks.WorkItems.Read
	manage := permission.IdentityPermissions.Tasks.WorkItems.Manage
	tid, id := uuid.NewString(), uuid.NewString()
	member := uuid.NewString()
	repo := workitemtest.NewFakeRepository()
	w, err := workitem.NewManual(workitem.NewParams{
		ID: workitem.ID(id), TenantID: tenant.ID(tid), Type: workitem.TypeFollowUp, Priority: workitem.PriorityMedium,
		Title: "Call the chemist", AssignedToMembershipID: member, AssignedByMembershipID: member, CreatedByMembershipID: member,
		DueAt: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC), Now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("workitem.NewManual: %v", err)
	}
	if err := repo.Add(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	working := app.Application{Queries: app.Queries{GetWorkItem: query.NewGetWorkItemHandler(repo)}}
	broken := app.Application{Queries: app.Queries{GetWorkItem: query.NewGetWorkItemHandler(failingItems{repo})}}

	get := httptest.NewRecorder()
	gr := writeAnswerRequest(t, tid, member, read)
	gr.SetPathValue("workItemId", id)
	handleGetWorkItem(log, working).ServeHTTP(get, gr)
	if get.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", get.Code, get.Body.String())
	}

	tests := []struct {
		name       string
		app        app.Application
		perms      []string
		wantStatus int
		wantBody   string
	}{
		{"a reader gets the GET's body", working, []string{read, manage}, http.StatusOK, get.Body.String()},
		{"a writer without read gets 204", working, []string{manage}, http.StatusNoContent, ""},
		{"a read failing after the commit is 204", broken, []string{read, manage}, http.StatusNoContent, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			writeWorkItemResult(rec, log, writeAnswerRequest(t, tid, member, tt.perms...), tt.app, tenant.ID(tid), workitem.ID(id), "start work item", nil)
			if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantBody {
				t.Fatalf("%d %q, want %d %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
		})
	}
}
