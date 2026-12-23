//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP bounds the container start;
// per-request HTTP uses t.Context(); every wait is a waitFor (15 s deadline) or a short settle window.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and router against a real Postgres.

// LVR-I12 (ADR 0077): the whole hand-over chain on the wired API and the worker's own subscribers,
// with nothing faked: a deactivation through HTTP (auto, by platform staff, with a reason in Hindi) →
// the outbox → the CRM and Tasks jobs (moving leads, reminders and tasks, and what the leaver held on a
// colleague's lead) → their two results, handled concurrently on two topics → identity's results and its
// one completion → the digests. And LVR-I4: a hand-over that never finished reads needs_attention and an
// admin's retry finishes it.

package host_test

import (
	"context"
	"encoding/json"
	"errors"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	identitysubscribers "github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/notificationstest"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	taskssubscribers "github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/tasks/taskstest"
)

// handoverStack is the worker's hand-over path on the fixture's database: the outbox forwarder and a
// router hosting the subscribers cmd/worker registers for it (built by the same bridges wiring), the
// Tasks "follows the lead" subscriber, the two Notifications subscribers, and a counter of completions.
type handoverStack struct {
	completions sync.Map // handover id -> *atomic.Int32
	start, stop func()
}

func (s *handoverStack) completed(id uuid.UUID) int32 {
	v, ok := s.completions.Load(id)
	if !ok {
		return 0
	}
	return v.(*atomic.Int32).Load()
}

func startHandoverStack(t *testing.T, pool *pgxpool.Pool, running bool) *handoverStack {
	t.Helper()
	log := hosttest.SilentLogger()
	tx := pg.NewTransactor(pool)
	ps := hosttest.PolicyStack{Pool: pool, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log)), Tx: tx}
	t.Cleanup(func() { _ = ps.Pubsub.Close() })

	hs := bridges.NewHandoverSubscribers(tx, host.NewProductionHierarchyReader(tx), log)
	tasksRepo := tasksadapters.NewWorkItemRepository(pool, tx)
	followLead := taskssubscribers.NewLeadAssignedSubscriber(taskscommand.NewMoveLeadWorkItemsHandler(tasksRepo, tasksadapters.NewLeadOwnershipPG(pool, tx), time.Now), log)
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(pool, tx), time.Now,
		func() notification.ID { return notification.ID(ids.NewV7().String()) })
	s := &handoverStack{}

	var handlers []cqrs.EventHandler
	handlers = append(handlers, identitysubscribers.HandoverResultHandlers(hs.Results)...)
	handlers = append(handlers, crmsubscribers.Handlers(nil, nil, nil, hs.CRM)...)
	handlers = append(handlers, taskssubscribers.Handlers(followLead, hs.Tasks)...)
	handlers = append(handlers, notificationssubscribers.Handlers(notificationssubscribers.NewLeadAssignedSubscriber(create, log), nil, nil, nil, nil,
		notificationssubscribers.NewMemberHandoverSubscriber(create, log), nil, nil, nil)...)
	handlers = append(handlers, cqrs.NewEventHandler("http.HandoverCompletions", func(_ context.Context, evt *identityevents.MemberHandoverCompletedV1) error {
		v, _ := s.completions.LoadOrStore(evt.HandoverID, &atomic.Int32{})
		v.(*atomic.Int32).Add(1)
		return nil
	}))
	ps.RunRouter(t, handlers)

	s.stop = func() {}
	s.start = func() {
		forwarder, err := messaging.NewOutboxForwarder(pool, ps.Pubsub, watermill.NewSlogLogger(log))
		if err != nil {
			t.Fatalf("messaging.NewOutboxForwarder: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Logf("forwarder: %v", err)
			}
		}()
		s.stop = func() { cancel(); <-done; _ = forwarder.Close(); s.stop = func() {} }
	}
	if running {
		s.start()
	}
	t.Cleanup(func() { s.stop() })
	return s
}

// handoverWorld is a company with a leaver (a Team Lead under the owner) who holds two leads, a
// pending reminder on one of them and on a colleague's lead, an open task on no lead, one on their own
// lead and one on the colleague's lead; and two teammates who may work leads and tasks (Sales
// Managers), the colleague the busier one.
type handoverWorld struct {
	f                    hosttest.HTTPFixture
	owner                hosttest.RegisteredTenant
	leaver, mate1, mate2 hosttest.CreatedMember
	report               hosttest.CreatedMember
	leadA, leadB, leadC  string
	remA, remC           string
	taskFree, taskA      string
	taskC                string
}

func newHandoverWorld(t *testing.T, f hosttest.HTTPFixture, name string) handoverWorld {
	t.Helper()
	w := handoverWorld{f: f, owner: f.RegisterAndLogin(t, name)}
	roleID := func(n string) string { return f.RoleIDByName(t, w.owner.AccessToken, n) }
	mk := func(prefix, roleName, manager string) hosttest.CreatedMember {
		m := f.CreateMember(t, w.owner, prefix)
		f.AssignRole(t, w.owner.AccessToken, m.MembershipID, roleID(roleName))
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+m.MembershipID+"/manager", w.owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager}); r.Status != http.StatusOK {
			t.Fatalf("link %s: %d %s", prefix, r.Status, r.Body)
		}
		return m
	}
	w.leaver = mk("leaver", role.SystemRoles.Tenant.TeamLead, w.owner.MembershipID)
	w.mate1 = mk("mate1", role.SystemRoles.Tenant.SalesManager, w.owner.MembershipID)
	w.mate2 = mk("mate2", role.SystemRoles.Tenant.SalesManager, w.owner.MembershipID)
	w.report = mk("report", role.SystemRoles.Tenant.SalesExecutive, w.leaver.MembershipID)

	tid := w.owner.TenantID
	w.leadA, w.leadB = f.SeedLeadAssignedTo(t, tid, w.leaver.MembershipID), f.SeedLeadAssignedTo(t, tid, w.leaver.MembershipID)
	w.leadC = f.SeedLeadAssignedTo(t, tid, w.mate1.MembershipID)
	f.SeedLeadAssignedTo(t, tid, w.mate1.MembershipID) // the colleague is the busier teammate
	w.remA, w.remC = uuid.NewString(), uuid.NewString()
	w.taskFree, w.taskA, w.taskC = uuid.NewString(), uuid.NewString(), uuid.NewString()
	ctx := t.Context()
	for _, r := range []struct{ id, lead string }{{w.remA, w.leadA}, {w.remC, w.leadC}} {
		crmtest.SeedPendingReminderBy(ctx, t, f.Pool, tenancy.ID(tid), r.id, r.lead, w.leaver.MembershipID, w.owner.MembershipID, time.Now().Add(24*time.Hour), "", nil, time.Now())
	}
	for _, x := range []struct {
		id, holder string
		lead       *string
	}{{w.taskFree, w.leaver.MembershipID, nil}, {w.taskA, w.leaver.MembershipID, &w.leadA}, {w.taskC, w.leaver.MembershipID, &w.leadC}, {uuid.NewString(), w.mate1.MembershipID, nil}} {
		taskstest.SeedPendingFollowUp(ctx, t, f.Pool, tenancy.ID(tid), x.id, x.holder, w.owner.MembershipID, x.lead)
	}
	// each lead's owner of record, as the lead-assigned events leave it in Tasks
	for _, o := range []struct{ lead, owner string }{{w.leadA, w.leaver.MembershipID}, {w.leadB, w.leaver.MembershipID}, {w.leadC, w.mate1.MembershipID}} {
		taskstest.SeedLeadOwner(ctx, t, f.Pool, tenancy.ID(tid), o.lead, o.owner)
	}
	return w
}

// holderOf reads who holds a lead, reminder or task now.
func (w handoverWorld) holderOf(t *testing.T, kind, id string) string {
	t.Helper()
	tid, ctx := w.owner.TenantID, t.Context()
	switch kind {
	case "lead":
		return crmtest.LeadAssignee(ctx, t, w.f.Pool, tenancy.ID(tid), id)
	case "reminder":
		return pgconv.UUIDFromPg(crmtest.Reminder(ctx, t, w.f.Pool, tenancy.ID(tid), id).AssignedToMembershipID).String()
	}
	return pgconv.UUIDFromPg(taskstest.WorkItem(ctx, t, w.f.Pool, tenancy.ID(tid), id).AssignedToMembershipID).String()
}

func (w handoverWorld) handover(t *testing.T) *ports.UserHandoverDto {
	t.Helper()
	u := w.f.GetUser(t, w.owner.AccessToken, w.leaver.MembershipID)
	return u.Handover
}

const leaverReason = "पुणे शाखा में चली गईं — moved to the Pune office"

func TestHTTP_LeaverHandover_TheWholeChainMovesTheWorkAndCompletesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	stack := startHandoverStack(t, f.Pool, true)
	w := newHandoverWorld(t, f, "wired")
	p := permission.IdentityPermissions
	operator := ids.NewV7().String()
	op := hosttest.MintOperatorJWTExact(t, f, operator, []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.RolesView}, false)

	dec := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+w.leaver.MembershipID+"/departures", op, ports.MarkUserLeftRequest{
		Reason: leaverReason, Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "auto"}},
	}, hosttest.ScopeHdr(w.owner.TenantID))
	var gone ports.UserDto
	if dec.Status != http.StatusOK || json.Unmarshal(dec.Body, &gone) != nil || gone.Handover == nil {
		t.Fatalf("deactivate by platform staff: %d %s", dec.Status, dec.Body)
	}
	hid := uuid.MustParse(gone.Handover.ID)

	hosttest.WaitFor(t, "the hand-over settles", func() bool { h := w.handover(t); return h != nil && h.Status == "done" })
	h := w.handover(t)
	if len(h.Work) != 2 || h.Reports.Moved != 1 || h.Reports.To != w.owner.MembershipID {
		t.Fatalf("hand-over %+v", h)
	}
	for _, r := range h.Work {
		if r.To != w.mate2.MembershipID || r.Chosen != "auto" || r.Assigned != 2 || r.Left != 0 {
			t.Errorf("%s: %+v, want both moved to the lighter teammate %s and nothing left", r.Kind, r, w.mate2.MembershipID)
		}
	}

	// the work moved: the leads (and the reminder on one) to the lighter teammate; what the leaver held
	// on the colleague's lead to that lead's owner; the task on the leaver's own lead followed its lead
	holder := w.holderOf
	hosttest.WaitFor(t, "the task on the leaver's lead follows the lead", func() bool { return holder(t, "task", w.taskA) == w.mate2.MembershipID })
	for what, c := range map[string]struct{ table, id, want string }{
		"lead A": {"lead", w.leadA, w.mate2.MembershipID}, "lead B": {"lead", w.leadB, w.mate2.MembershipID},
		"the reminder on lead A": {"reminder", w.remA, w.mate2.MembershipID}, "the reminder on the colleague's lead": {"reminder", w.remC, w.mate1.MembershipID},
		"the task on no lead": {"task", w.taskFree, w.mate2.MembershipID}, "the task on the colleague's lead": {"task", w.taskC, w.mate1.MembershipID},
	} {
		if got := holder(t, c.table, c.id); got != c.want {
			t.Errorf("%s is with %s, want %s", what, got, c.want)
		}
	}
	// a hand-over moves the assignee, never the creator of record
	for _, id := range []string{w.remA, w.remC} {
		if by := pgconv.UUIDFromPg(crmtest.Reminder(t.Context(), t, f.Pool, tenancy.ID(w.owner.TenantID), id).CreatedByMembershipID).String(); by != w.owner.MembershipID {
			t.Errorf("reminder %s is created by %s after the hand-over, want %s", id, by, w.owner.MembershipID)
		}
	}

	// every history row of the hand-over carries its id, the reason and the operator (never a member)
	reason := "Left the company: " + leaverReason
	stamped := func(batch pgtype.UUID, reasonOf string, by pgtype.UUID, op pgtype.UUID) bool {
		return batch == pgtype.UUID{Bytes: hid, Valid: true} && reasonOf == reason && op == pgtype.UUID{Bytes: uuid.MustParse(operator), Valid: true} && !by.Valid
	}
	got := map[string]int{}
	ctx, tid := t.Context(), w.owner.TenantID
	for _, lead := range []string{w.leadA, w.leadB, w.leadC} {
		for _, r := range crmtest.LeadAssignmentHistory(ctx, t, f.Pool, tenancy.ID(tid), lead) {
			if stamped(r.BatchID, r.Reason, r.AssignedByMembershipID, r.ActOperatorID) {
				got["crm.assignment_history"]++
			}
		}
		for _, r := range crmtest.LeadReminderHistory(ctx, t, f.Pool, tenancy.ID(tid), lead) {
			if stamped(r.BatchID, r.Reason, r.AssignedByMembershipID, r.ActOperatorID) {
				got["crm.reminder_assignment_history"]++
			}
		}
	}
	for _, task := range []string{w.taskFree, w.taskA, w.taskC} {
		for _, r := range taskstest.WorkItemHistory(ctx, t, f.Pool, tenancy.ID(tid), task) {
			if stamped(r.BatchID, r.Reason, r.AssignedByMembershipID, r.ActOperatorID) {
				got["tasks.work_item_assignment_history"]++
			}
		}
	}
	for _, table := range []string{"crm.assignment_history", "crm.reminder_assignment_history", "tasks.work_item_assignment_history"} {
		if got[table] != 2 {
			t.Errorf("%s: %d rows of the hand-over stamped with the operator and the reason, want 2", table, got[table])
		}
	}

	// one completion, whatever the order the two results arrived in, and the digests
	hosttest.WaitFor(t, "the completion", func() bool { return stack.completed(hid) == 1 })
	time.Sleep(300 * time.Millisecond) // arch-test:wait-justified — a settle window: a second completion would arrive by now
	if n := stack.completed(hid); n != 1 {
		t.Fatalf("%d completions, want exactly 1", n)
	}
	notices := func(who, category string) int {
		var n int
		if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			n, err = notificationstest.CountOfCategory(ctx, tx, tenancy.ID(tid), who, category)
			return err
		}); err != nil {
			t.Fatalf("count %s notices: %v", category, err)
		}
		return n
	}
	hosttest.WaitFor(t, "the receiver's digests", func() bool { return notices(w.mate2.MembershipID, "member_handover") == 2 })
	if n := notices(w.mate2.MembershipID, "lead_assigned"); n != 0 {
		t.Errorf("the receiver got %d lead batch notices; a hand-over is told by its digest only", n)
	}
	if n := notices(w.report.MembershipID, "member_handover"); n != 1 {
		t.Errorf("the moved report got %d notices, want 1 (a new manager)", n)
	}
}

func TestHTTP_LeaverHandover_AStalledHandoverNeedsAttentionAndARetryFinishesIt(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	stack := startHandoverStack(t, f.Pool, false) // the worker is down: nothing reports
	w := newHandoverWorld(t, f, "stalled")

	dec := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.leaver.MembershipID+"/departures", w.owner.AccessToken, ports.MarkUserLeftRequest{
		Reason: "resigned", Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "member", MembershipID: w.mate2.MembershipID}},
	})
	var gone ports.UserDto
	if dec.Status != http.StatusOK || json.Unmarshal(dec.Body, &gone) != nil || gone.Handover == nil || gone.Handover.Status != "running" {
		t.Fatalf("deactivate: %d %s", dec.Status, dec.Body)
	}
	retry := func() hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.leaver.MembershipID+"/handover-retries", w.owner.AccessToken, nil)
	}
	if r := retry(); r.Status != http.StatusOK || w.handover(t).Status != "running" {
		t.Fatalf("a retry while running: %d %s, want the member as is", r.Status, r.Body)
	}

	// a quarter of an hour passes with no report
	hosttest.OwnerExec(t, f.Pool, func(ctx context.Context, q *stddb.Queries) error { return q.AgeMemberHandover(ctx, gone.Handover.ID) })
	if s := w.handover(t).Status; s != "needs_attention" {
		t.Fatalf("status %q, want needs_attention", s)
	}
	var listed ports.ListUsersResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users?status=left", w.owner.AccessToken, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &listed) != nil ||
		!slices.ContainsFunc(listed.Users, func(u ports.UserDto) bool { return u.Handover != nil && u.Handover.Status == "needs_attention" }) {
		t.Fatalf("the Team list does not flag the stalled hand-over: %s", r.Body)
	}

	// the worker is back; the retry re-sends the plan and the hand-over settles once
	stack.start()
	r := retry()
	var after ports.UserDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &after) != nil || after.Handover.Status != "running" {
		t.Fatalf("retry: %d %s, want running again", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the retried hand-over settles", func() bool { h := w.handover(t); return h != nil && h.Status == "done" })
	hid := uuid.MustParse(gone.Handover.ID)
	hosttest.WaitFor(t, "the completion", func() bool { return stack.completed(hid) == 1 })
	if got := w.holderOf(t, "lead", w.leadA); got != w.mate2.MembershipID {
		t.Errorf("lead A is with %s, want the named member", got)
	}
	got := hosttest.TenantRead(t, f.Pool, w.owner.TenantID, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountHandoverRetriesByMember(ctx, stddb.CountHandoverRetriesByMemberParams{HandoverID: hid.String(), MemberID: w.owner.MembershipID})
	})
	if got != 1 {
		t.Errorf("%d retry rows, want the one that re-sent the plan", got)
	}
}
