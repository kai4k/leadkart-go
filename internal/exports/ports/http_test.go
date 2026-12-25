package ports_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest/exportrequesttest"
	"github.com/leadkart/leadkart-go/internal/exports/ports"
)

type claims map[string]*tokenclaims.Claims

func (c claims) Verify(token string) (*tokenclaims.Claims, error) {
	if got, ok := c[token]; ok {
		return got, nil
	}
	return nil, errors.New("unknown token")
}

func signedInAs(member string) *tokenclaims.Claims {
	c := &tokenclaims.Claims{TenantID: "company", MembershipID: member, SecurityStamp: "stamp", FamilyID: "family"}
	c.Subject = uuid.NewString()
	return c
}

type fresh struct{}

func (fresh) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

type files struct{}

func (files) OpenFile(context.Context, tenancy.ID, exportrequest.ID) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("a,b")), nil
}

// The handlers own the refusals' statuses and the download's permission check against the caller's claims.
func TestExportRoutes_AnswerEachRefusal(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	member := uuid.NewString()
	repo := exportrequesttest.NewFakeRepository()
	add := func(route string, finish func(*exportrequest.ExportRequest) error) string {
		id := exportrequest.ID(uuid.NewString())
		e, err := exportrequest.New(id, "company", member, exportrequest.Spec{Route: route, Name: "things", Format: "csv", Query: id.String()}, []byte(`{}`), now)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if _, err := repo.Add(t.Context(), e); err != nil {
			t.Fatalf("Add: %v", err)
		}
		if finish != nil {
			if err := repo.UpdateByID(t.Context(), "company", id, finish); err != nil {
				t.Fatalf("finish: %v", err)
			}
		}
		return id.String()
	}
	readyAt := func(at time.Time) func(*exportrequest.ExportRequest) error {
		return func(e *exportrequest.ExportRequest) error { return e.MarkReady("things.csv", 1, at) }
	}
	ready, gated := add("open", readyAt(now)), add("gated", readyAt(now))
	old, pending := add("open", readyAt(now.Add(-2*exportrequest.TTL))), add("open", nil)
	failed := add("open", func(e *exportrequest.ExportRequest) error { return e.MarkFailed(now) })

	a := app.New(repo, files{}, []app.Builder{{Route: "open"}, {Route: "gated", Permissions: []string{"nobody.holds.this"}}}, func() time.Time { return now })
	tokens := claims{
		"requester": signedInAs(member),
		"colleague": signedInAs(uuid.NewString()),
	}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.DiscardHandler), a, tokens, fresh{})

	for name, c := range map[string]struct {
		token, path string
		want        int
	}{
		"status":             {"requester", ready, http.StatusOK},
		"file":               {"requester", ready + "/file", http.StatusOK},
		"colleague status":   {"colleague", ready, http.StatusNotFound},
		"colleague file":     {"colleague", ready + "/file", http.StatusNotFound},
		"not finished":       {"requester", pending + "/file", http.StatusConflict},
		"failed":             {"requester", failed + "/file", http.StatusConflict},
		"expired":            {"requester", old + "/file", http.StatusGone},
		"permission is gone": {"requester", gated + "/file", http.StatusForbidden},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/exports/"+c.path, nil)
		req.Header.Set("Authorization", "Bearer "+c.token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: status %d want %d: %s", name, rec.Code, c.want, rec.Body)
		}
	}
}
