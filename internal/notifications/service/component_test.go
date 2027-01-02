//go:build integration

// The Notifications component test (ADR 0062): the real application, repository and subscribers
// behind the real routes and permission gates, with the neighbours faked. Who is told what is
// proven in ports/subscribers, the SQL in adapters.
//
// arch-test:no-timeout-needed — every request carries t.Context().
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/ports"
	"github.com/leadkart/leadkart-go/internal/notifications/service"
)

var sharedPG *pgtest.Container //nolint:gochecknoglobals // one per test binary

func TestMain(m *testing.M) {
	for _, s := range ports.ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			panic(err)
		}
	}
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

type tokens map[string]*jwt.Claims

func (v tokens) Verify(token string) (*jwt.Claims, error) {
	if c, ok := v[token]; ok {
		return c, nil
	}
	return nil, jwt.ErrInvalidToken
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// elsewhere answers who is told of a sign-in on another device.
type elsewhere []memberid.ID

func (e elsewhere) SignedInElsewhere(context.Context, uuid.UUID, tenancy.ID, memberid.ID) (command.SignedInElsewhere, error) {
	return command.SignedInElsewhere{Name: "Asha Rao", Tell: e}, nil
}

type call func(token, method, path string, want int) map[string]any

func seedCompany(t *testing.T, repo *identityadapters.TenantRepository) uuid.UUID {
	t.Helper()
	id := uuid.New()
	s, err := slug.New("ntf-" + id.String()[24:])
	require.NoError(t, err)
	addr, err := email.New("admin@ntf.test")
	require.NoError(t, err)
	company, err := tenant.New(tenancy.ID(id.String()), s, "Ntf Pharma Pvt Ltd", "Ntf", addr, time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), company))
	return id
}

// A company's event reaches its admin's inbox over HTTP and nobody else's; the admin reads and
// dismisses it; a second delivery adds nothing.
func TestNotifications_AnEventReachesItsRecipientsInbox(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	companies := identityadapters.NewTenantRepository(pool, tx)
	company, other := seedCompany(t, companies), seedCompany(t, companies)
	admin, peer := uuid.New(), uuid.New()

	inbox := permission.IdentityPermissions.Notifications.Inbox
	claims := func(company uuid.UUID, member uuid.UUID, perms ...string) *jwt.Claims {
		c := &jwt.Claims{
			TenantID: company.String(), TenantSlug: "acme", MembershipID: member.String(),
			SecurityStamp: "stamp", FamilyID: uuid.NewString(), Permissions: perms,
		}
		c.Subject = uuid.NewString()
		return c
	}
	verifier := tokens{
		"admin":  claims(company, admin, inbox.Read, inbox.Manage),
		"peer":   claims(company, peer, inbox.Read, inbox.Manage),
		"reader": claims(company, admin, inbox.Read),
		"bare":   claims(company, admin),
		"other":  claims(other, admin, inbox.Read, inbox.Manage),
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	application := service.NewApplication(pool, tx, time.Now)
	handlers := service.NewEventHandlers(application, service.Neighbours{
		SignedInElsewhere: elsewhere{memberid.ID(admin.String())},
		// Never reached here; the constructors only refuse a missing neighbour.
		StockAlerts: struct {
			command.StockAlertRecipientResolver
		}{},
		Approvers: struct{ command.ApproverResolver }{},
		PeopleApprovers: struct {
			command.PeopleApproverResolver
		}{},
		EmailChangeApprovers: struct {
			command.EmailChangeApproverResolver
		}{},
		ReceivableAlerts: struct {
			command.ReceivableAlertRecipientResolver
		}{},
		PurchaseAlerts: struct {
			command.PurchaseAlertRecipientResolver
		}{},
		MarketplaceAlerts: struct {
			command.MarketplaceAlertRecipientResolver
		}{},
		LeadAssigners: struct{ command.LeadAssignerResolver }{},
		CompanyAdmins: struct{ command.CompanyAdminResolver }{},
		SavedSearches: struct{ command.SavedSearchMatcher }{},
		ActiveMembers: struct{ command.ActiveMemberChecker }{},
		CompanyClock:  struct{ command.CompanyOffsetReader }{},
		ReorderRecipients: struct {
			command.ReorderRecipientResolver
		}{},
		LeadConverted: struct {
			command.LeadConvertedRecipientResolver
		}{},
	}, log)
	mux := http.NewServeMux()
	ports.AddRoutes(mux, log, application, verifier, freshStamps{})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	do := call(func(token, method, path string, want int) map[string]any {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/api/v1/notifications"+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { require.NoError(t, res.Body.Close()) }()
		var out map[string]any
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, want, res.StatusCode, "%s %s: %s", method, path, raw)
		if len(raw) > 0 {
			require.NoError(t, json.Unmarshal(raw, &out))
		}
		return out
	})

	event := &identityevents.PersonSessionStartedV1{
		PersonID: uuid.New(), SessionID: uuid.New(), PreviousSessionID: uuid.New(),
		SessionTenantID: company, SessionMembershipID: uuid.New(),
	}
	deliver(t, handlers, event)
	deliver(t, handlers, event)

	items := func(token string) []any {
		t.Helper()
		list, _ := do(token, http.MethodGet, "", http.StatusOK)["items"].([]any)
		return list
	}
	got := items("admin")
	require.Len(t, got, 1)
	require.Empty(t, items("peer"))
	require.Empty(t, items("other"))
	id, _ := got[0].(map[string]any)["id"].(string)

	require.Len(t, items("bare"), 1)
	require.EqualValues(t, 1, do("bare", http.MethodGet, "/unread-count", http.StatusOK)["unread_count"])
	do("bare", http.MethodPost, "/"+id+"/read", http.StatusForbidden)
	do("reader", http.MethodPost, "/"+id+"/read", http.StatusForbidden)
	do("peer", http.MethodPost, "/"+id+"/read", http.StatusNotFound)
	do("other", http.MethodPost, "/"+id+"/dismiss", http.StatusNotFound)
	require.EqualValues(t, 1, do("admin", http.MethodGet, "/unread-count", http.StatusOK)["unread_count"])

	do("admin", http.MethodPost, "/"+id+"/read", http.StatusNoContent)
	require.EqualValues(t, 0, do("admin", http.MethodGet, "/unread-count", http.StatusOK)["unread_count"])
	do("admin", http.MethodPost, "/"+id+"/dismiss", http.StatusNoContent)
	require.Empty(t, items("admin"))
	// latest_id names the newest arrival whatever was read or dismissed, so a poll never guesses from the count.
	require.Equal(t, id, do("admin", http.MethodGet, "/unread-count", http.StatusOK)["latest_id"])
	require.NotContains(t, do("peer", http.MethodGet, "/unread-count", http.StatusOK), "latest_id")
}

// deliver hands the event to the module's handlers for its type, as the router would.
func deliver(t *testing.T, handlers []cqrs.EventHandler, event *identityevents.PersonSessionStartedV1) {
	t.Helper()
	delivered := 0
	for _, h := range handlers {
		if _, ok := h.NewEvent().(*identityevents.PersonSessionStartedV1); ok {
			require.NoError(t, h.Handle(t.Context(), event))
			delivered++
		}
	}
	require.Equal(t, 1, delivered)
}
