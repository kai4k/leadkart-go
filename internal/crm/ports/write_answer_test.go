package ports

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/crm/app"
	cmdquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ADR 0074 for CRM: a lead write answers the body GET /crm/leads/{id} returns to
// that caller; a caller who may write but not read gets 204; a write whose
// follow-up read fails answers 204, never an error.

type readFailingLeads struct{ crmlead.Repository }

func (readFailingLeads) GetListed(_ context.Context, _ tenant.ID, _ crmlead.ID) (crmlead.Listed, error) {
	return crmlead.Listed{}, errors.New("read side down")
}

func (readFailingLeads) GetByID(_ context.Context, _ tenant.ID, _ crmlead.ID) (*crmlead.CrmLead, error) {
	return nil, errors.New("read side down")
}

func writeRoutes() []accessRoute {
	var out []accessRoute
	for _, rt := range accessRoutes() {
		switch rt.name {
		case "change stage", "change temperature", "convert", "lose", "update profile":
			out = append(out, rt)
		}
	}
	return out
}

func getLeadBody(t *testing.T, w *accessWorld, c *jwt.Claims) string {
	t.Helper()
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodGet, "/", nil)
	r.SetPathValue("leadId", w.leadID)
	rec := httptest.NewRecorder()
	handleGetLead(silentLog(), w.app).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET lead: %d %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestLeadWrites_AnswerTheGETBody(t *testing.T) {
	t.Parallel()
	for _, rt := range writeRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			c := w.claims(w.owner)
			rec := rt.call(t, w, c)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s, want 200", rt.name, rec.Code, rec.Body.String())
			}
			if want := getLeadBody(t, w, c); rec.Body.String() != want {
				t.Errorf("%s body differs from GET\n got  %s\n want %s", rt.name, rec.Body.String(), want)
			}
		})
	}
}

func TestLeadWrites_WithoutReadPermission_Answer204AndStillCommit(t *testing.T) {
	t.Parallel()
	manage := permission.IdentityPermissions.Crm.Leads.Manage
	for _, rt := range writeRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			// the assignee holds manage but NOT read (claims() adds read, so build the claims by hand)
			c := &jwt.Claims{MembershipID: w.owner, TenantID: w.tenantID, TenantSlug: "acme", Permissions: []string{manage}}
			rec := rt.call(t, w, c)
			if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
				t.Fatalf("%s: %d %q, want 204 with no body", rt.name, rec.Code, rec.Body.String())
			}
			if !rt.changed(t, w) {
				t.Errorf("%s: the 204 write did not commit", rt.name)
			}
		})
	}
}

func TestLeadWrites_ReadFailingAfterCommit_Answer204(t *testing.T) {
	t.Parallel()
	for _, rt := range writeRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			w.app = app.Application{Commands: w.app.Commands, Queries: app.Queries{GetLead: cmdquery.NewGetLeadHandler(readFailingLeads{w.leads})}}
			rec := rt.call(t, w, w.claims(w.owner))
			if rec.Code != http.StatusNoContent || strings.TrimSpace(rec.Body.String()) != "" {
				t.Fatalf("%s: %d %q, want 204: the write committed, the read failed", rt.name, rec.Code, rec.Body.String())
			}
			if !rt.changed(t, w) {
				t.Errorf("%s: the write did not commit", rt.name)
			}
		})
	}
}
