//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): none of its own. This is the module's component test:
// the real Tasks module over HTTP and its event handlers, its own database, fake neighbours.
//
// arch-test:no-timeout-needed — in-process handlers over a local database.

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
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
	"github.com/leadkart/leadkart-go/internal/tasks/ports"
	"github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/tasks/service"
)

var sharedPG *pgtest.Container //nolint:gochecknoglobals // one per test binary

func TestMain(m *testing.M) {
	// the host's registry seals the list specs before it serves (ADR 0089)
	for _, s := range ports.ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			panic(err)
		}
	}
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) {
		sharedPG = c
	})
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

type fakeTokens map[string]*tokenclaims.Claims

func (f fakeTokens) Verify(token string) (*tokenclaims.Claims, error) {
	if c, ok := f[token]; ok {
		return c, nil
	}
	return nil, jwtv5.ErrTokenSignatureInvalid
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// company is the neighbours' answers: who is still in the company and who may work tasks.
type company map[string]bool

func (company) ManagerOf(context.Context, tenancy.ID, string) (string, error) {
	return "", nil
}

func (c company) ExistsCurrentInTenant(_ context.Context, _ tenancy.ID, m string) (bool, error) {
	return c[m], nil
}

func (c company) MayWorkTasks(_ context.Context, _ tenancy.ID, m string) (bool, error) {
	return c[m], nil
}

func (c company) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return nil, nil
}

func (c company) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return nil, nil
}

type world struct {
	pool             *pgxpool.Pool
	url              string
	tid              uuid.UUID
	owner, rep, bare string
	gone             string
	handlers         []cqrs.EventHandler
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{pool: sharedPG.Pool(t), tid: uuid.New(), owner: uuid.NewString(), rep: uuid.NewString(), bare: uuid.NewString(), gone: uuid.NewString()}
	tx := pg.NewTransactor(w.pool)
	members := company{w.owner: true, w.rep: true, w.bare: true}
	n := service.Neighbours{Members: members, Team: members, Perms: members, Offsets: indiaOffset{}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := permission.IdentityPermissions.Tasks.WorkItems
	tokens := fakeTokens{"owner": {
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
		TenantID:         w.tid.String(), TenantSlug: "acme", MembershipID: w.owner, SecurityStamp: "stamp", FamilyID: "f",
		Permissions: []string{p.Read, p.Manage, p.Reassign, p.ReadAll},
	}, "rep": {
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
		TenantID:         w.tid.String(), TenantSlug: "acme", MembershipID: w.rep, SecurityStamp: "stamp", FamilyID: "f",
		Permissions: []string{p.Read, p.Manage},
	}, "bare": {
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
		TenantID:         w.tid.String(), TenantSlug: "acme", MembershipID: w.bare, SecurityStamp: "stamp", FamilyID: "f",
	}}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, log, service.NewApplication(w.pool, tx, n, time.Now), tokens, freshStamps{})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	w.url = srv.URL
	w.handlers = service.NewEventHandlers(w.pool, tx, service.NewMemberHandover(w.pool, tx, n), members, log)
	return w
}

func (w *world) call(t *testing.T, method, path, body string, want int) map[string]any {
	t.Helper()
	return w.callAs(t, "owner", method, "/work-items"+path, body, want)
}

func (w *world) callAs(t *testing.T, token, method, path, body string, want int) map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, w.url+"/api/v1/tasks"+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equalf(t, want, res.StatusCode, "%s %s: %s", method, path, raw)
	out := map[string]any{}
	if len(raw) > 0 {
		require.NoError(t, json.Unmarshal(raw, &out))
	}
	return out
}

func (w *world) deliver(t *testing.T, name string, event any) {
	t.Helper()
	for _, h := range w.handlers {
		if h.HandlerName() == name {
			require.NoError(t, h.Handle(tenancy.WithID(t.Context(), tenancy.ID(w.tid.String())), event))
			return
		}
	}
	t.Fatalf("no handler %s", name)
}

func (w *world) create(t *testing.T, assignee string) string {
	t.Helper()
	body := `{"type":"follow_up","title":"Call the chemist","assigned_to_membership_id":"` + assignee + `","due_at":"2027-03-10T06:30:00Z"}`
	return w.call(t, http.MethodPost, "", body, http.StatusCreated)["work_item_id"].(string)
}

// tasks lists the company's tasks the query keeps.
func (w *world) tasks(t *testing.T, query string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, it := range w.call(t, http.MethodGet, "?"+query, "", http.StatusOK)["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

func TestTasks_ManualTaskJourney(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.create(t, w.owner)
	w.call(t, http.MethodPost, "", `{"type":"follow_up","title":"x","assigned_to_membership_id":"`+w.gone+`","due_at":"2027-03-10T06:30:00Z"}`, http.StatusUnprocessableEntity)

	w.call(t, http.MethodPost, "/"+id+"/reassign", `{"new_assignee_membership_id":"`+w.rep+`","reason":"their area"}`, http.StatusOK)
	require.Len(t, w.call(t, http.MethodGet, "/"+id+"/assignments", "", http.StatusOK)["items"], 1)
	w.call(t, http.MethodPost, "/"+id+"/start", "", http.StatusOK)
	w.call(t, http.MethodPost, "/"+id+"/complete", "", http.StatusOK)

	got := w.call(t, http.MethodGet, "/"+id, "", http.StatusOK)
	require.Equal(t, "completed", got["state"])
	require.Equal(t, w.rep, got["assigned_to_membership_id"])
}

func TestTasks_ChequeFollowUpMovesWithItsLeadAndCloses(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	cheque, lead, now := uuid.NewString(), uuid.New(), time.Now().UTC()
	w.deliver(t, subscribers.HandlerChequeBounced, &ordersevents.ChequeBouncedV1{
		ChequeID: cheque, TenantIDClaim: w.tid, CustomerLeadID: lead.String(), Presentation: 1, Reason: "insufficient_funds",
		S138Eligible: true, MemoReceivedOn: now, RecordedByMembershipID: w.owner,
	})
	require.Len(t, w.tasks(t, "open=true&assignee="+w.owner), 1)

	w.deliver(t, subscribers.HandlerLeadAssigned, &crmevents.CrmLeadAssignedV1{
		LeadID: lead, TenantIDClaim: w.tid, PreviousAssignee: uuid.MustParse(w.owner), AssigneeMembershipID: uuid.MustParse(w.rep), AssignedByMembershipID: uuid.MustParse(w.owner), AssignmentVersion: 2, OccurredAtUTC: now,
	})
	require.Len(t, w.tasks(t, "open=true&assignee="+w.rep), 1)

	w.deliver(t, subscribers.HandlerChequeSettled, &ordersevents.ChequeSettledV1{ChequeID: cheque, TenantIDClaim: w.tid, Presentation: 1, RecordedByMembershipID: w.owner})
	require.Empty(t, w.tasks(t, "open=true"))
}

func TestTasks_ALeaversTasksMoveToTheReceiver(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	leaver := uuid.New()
	// the leaver was current when the task was given to them
	id := w.create(t, w.rep)
	w.deliver(t, subscribers.HandlerMemberHandover, &identityevents.MembershipLeftV1{
		MembershipID: uuid.MustParse(w.rep), PersonID: leaver, TenantIDClaim: w.tid, OccurredAtUTC: time.Now().UTC(),
		Handover: &identityevents.MemberHandoverPlan{HandoverID: uuid.New(), RequestedBy: uuid.MustParse(w.owner), To: "member", TargetMembershipID: uuid.MustParse(w.owner)},
	})
	require.Equal(t, w.owner, w.call(t, http.MethodGet, "/"+id, "", http.StatusOK)["assigned_to_membership_id"])
}

func TestTasks_ReviewSubmitReturnSubmitApproveReplays(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.call(t, http.MethodPost, "", `{"type":"manual","title":"Count stock","assigned_to_membership_id":"`+w.rep+`","due_at":"2027-03-10T06:30:00Z","review_required":true}`, http.StatusCreated)["work_item_id"].(string)
	item := "/work-items/" + id
	require.Equal(t, "review_required", w.callAs(t, "rep", http.MethodPost, item+"/complete", "", http.StatusConflict)["error"])

	w.callAs(t, "rep", http.MethodPost, item+"/submit", `{"note":"done"}`, http.StatusOK)
	w.callAs(t, "rep", http.MethodPost, item+"/submit", `{}`, http.StatusOK) // replay
	require.Len(t, w.tasks(t, "box=to_review"), 1)
	w.callAs(t, "owner", http.MethodPost, item+"/return", `{}`, http.StatusUnprocessableEntity)
	w.callAs(t, "owner", http.MethodPost, item+"/return", `{"comment":"add the batch number"}`, http.StatusOK)
	require.Empty(t, w.tasks(t, "box=to_review"))

	w.callAs(t, "rep", http.MethodPost, item+"/submit", `{}`, http.StatusOK)
	got := w.callAs(t, "owner", http.MethodPost, item+"/approve", `{}`, http.StatusOK)
	require.Equal(t, "completed", got["state"])
	require.Equal(t, "not_in_review", w.callAs(t, "owner", http.MethodPost, item+"/approve", `{}`, http.StatusConflict)["error"])
	require.Len(t, w.callAs(t, "owner", http.MethodGet, item+"/reviews", "", http.StatusOK)["items"], 4)
}

func TestTasks_SeriesCreatePauseResumeAndOccurrenceReplays(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	body := `{"title":"Count stock","type":"manual","assigned_to_membership_id":"` + w.rep + `","recurrence":{"kind":"daily"},"due_minute":600,"starts_on":"2020-01-01"}`
	id := w.callAs(t, "owner", http.MethodPost, "/series", body, http.StatusCreated)["series_id"].(string)
	series := "/series/" + id
	require.Equal(t, false, w.callAs(t, "owner", http.MethodPost, series+"/pause", "", http.StatusOK)["active"])
	require.Equal(t, true, w.callAs(t, "owner", http.MethodPost, series+"/resume", "", http.StatusOK)["active"])
	require.Equal(t, "Count shelves", w.callAs(t, "owner", http.MethodPatch, series, `{"title":"Count shelves"}`, http.StatusOK)["title"])
	require.Len(t, w.callAs(t, "owner", http.MethodGet, "/series?sort=title:asc", "", http.StatusOK)["items"], 1)

	occurred := &tasksevents.TaskSeriesOccurredV1{
		SeriesID: uuid.MustParse(id), TenantIDClaim: w.tid, OccurrenceDate: "2027-03-10", DueAtUTC: time.Date(2027, 3, 10, 4, 30, 0, 0, time.UTC),
		Title: "Count shelves", Type: "manual", Priority: "medium",
		AssignedToMembershipID: uuid.MustParse(w.rep), AssignedByMembershipID: uuid.MustParse(w.owner),
	}
	w.deliver(t, subscribers.HandlerSeriesOccurred, occurred)
	w.deliver(t, subscribers.HandlerSeriesOccurred, occurred)
	raised := w.tasks(t, "open=true")
	require.Len(t, raised, 1)
	require.Equal(t, id, raised[0]["series_id"])
}

func TestTasks_OwnRecords_AreReadWithNoPermission(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	own, others := w.create(t, w.bare), w.create(t, w.rep)
	series := w.callAs(t, "owner", http.MethodPost, "/series", `{"title":"Count stock","type":"manual","assigned_to_membership_id":"`+w.rep+
		`","recurrence":{"kind":"daily"},"due_minute":600,"starts_on":"2020-01-01"}`, http.StatusCreated)["series_id"].(string)

	items := w.callAs(t, "bare", http.MethodGet, "/work-items", "", http.StatusOK)["items"].([]any)
	require.Len(t, items, 1)
	require.Equal(t, own, items[0].(map[string]any)["id"])
	require.Empty(t, w.callAs(t, "bare", http.MethodGet, "/work-items?box=to_review", "", http.StatusOK)["items"])
	w.callAs(t, "bare", http.MethodGet, "/work-items/"+own, "", http.StatusOK)
	w.callAs(t, "bare", http.MethodGet, "/work-items/"+own+"/assignments", "", http.StatusOK)
	w.callAs(t, "bare", http.MethodGet, "/work-items/dashboard", "", http.StatusOK)
	require.Empty(t, w.callAs(t, "bare", http.MethodGet, "/series", "", http.StatusOK)["items"])
	for _, path := range []string{"/work-items/" + others, "/work-items/" + others + "/assignments", "/series/" + series} {
		w.callAs(t, "bare", http.MethodGet, path, "", http.StatusNotFound)
	}
	w.callAs(t, "bare", http.MethodPost, "/work-items/"+own+"/start", "", http.StatusForbidden)
}

// indiaOffset is the business-day bridge's default.
type indiaOffset struct{}

func (indiaOffset) OffsetMinutes(context.Context, tenancy.ID) (int, error) { return 330, nil }
