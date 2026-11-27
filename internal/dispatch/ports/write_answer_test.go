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
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// ADR 0074 for Dispatch: a consignment-note write answers the body GET returns to
// a caller who may read it; 204 to a caller who may not; 204 (never an error) when
// the follow-up read fails after the write committed.

type failingNotes struct{ consignmentnote.Repository }

func (failingNotes) GetByID(context.Context, tenant.ID, consignmentnote.ID) (*consignmentnote.ConsignmentNote, error) {
	return nil, errors.New("read side down")
}

func answerRequest(t *testing.T, tid string, perms ...string) *http.Request {
	t.Helper()
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme", Permissions: perms}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	return httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody)
}

func TestWriteNoteResult_TheGETBodyThe204AndTheReadFailure(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	read := permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read
	manage := permission.IdentityPermissions.Dispatch.ConsignmentNotes.Manage
	tid, noteID := uuid.NewString(), uuid.NewString()
	repo := consignmentnotetest.NewFakeRepository()
	note, err := consignmentnote.New(consignmentnote.NewInput{
		ID: consignmentnote.ID(noteID), TenantID: tenant.ID(tid), OrderID: consignmentnote.OrderID(uuid.NewString()), CustomerLeadID: consignmentnote.LeadID(uuid.NewString()),
		CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, CreatedByMembershipID: "0190a000-0000-7000-8000-0000000000aa",
		Now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("consignmentnote.New: %v", err)
	}
	if err := repo.Add(t.Context(), note); err != nil {
		t.Fatal(err)
	}
	working := app.Application{Queries: app.Queries{GetConsignmentNote: query.NewGetConsignmentNoteHandler(repo)}}
	broken := app.Application{Queries: app.Queries{GetConsignmentNote: query.NewGetConsignmentNoteHandler(failingNotes{repo})}}

	get := httptest.NewRecorder()
	all := permission.IdentityPermissions.Orders.Orders.ReadAll // the all scope on orders (ADR 0076 N-9), as the dispatch roles hold it
	gr := answerRequest(t, tid, read, all)
	gr.SetPathValue("consignmentNoteId", noteID)
	handleGet(log, working).ServeHTTP(get, gr)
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
		{"a reader gets the GET's body", working, []string{read, manage, all}, http.StatusOK, get.Body.String()},
		{"a writer without read gets 204", working, []string{manage, all}, http.StatusNoContent, ""},
		{"a read failing after the commit is 204", broken, []string{read, manage, all}, http.StatusNoContent, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			writeNoteResult(rec, log, answerRequest(t, tid, tt.perms...), tt.app, tenant.ID(tid), consignmentnote.ID(noteID), "mark dispatched", nil)
			if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantBody {
				t.Fatalf("%d %q, want %d %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
		})
	}
}
