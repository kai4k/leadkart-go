//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP bounds the container start;
// per-request HTTP uses t.Context(); every wait is a waitFor (15 s deadline) or a short settle window.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and router against a real Postgres.
//
// arch-test:raw-sql-justified — the leaver's book (leads, reminders, tasks and the tasks' lead owners) is
// seeded in single statements, as rows the API has no way to create in one call (a lead purchase, a
// reminder and a task on someone else's lead); the history rows the hand-over wrote are read back by
// batch id, which no API answers; and the hand-over is aged as the database owner to reach its bound.

// LVR-I12 (ADR 0077): the whole hand-over chain on the wired API and the worker's own subscribers,
// with nothing faked: a deactivation through HTTP (auto, by platform staff, with a reason in Hindi) →
// the outbox → the CRM and Tasks jobs (moving leads, reminders and tasks, and what the leaver held on a
// colleague's lead) → their two results, handled concurrently on two topics → identity's results and its
// one completion → the digests. And LVR-I4: a hand-over that never finished reads needs_attention and an
// admin's retry finishes it.

package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	identitysubscribers "github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	taskssubscribers "github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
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
	log := silentLogger()
	tx := pg.NewTransactor(pool)
	ps := policyStack{pool: pool, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log)), tx: tx}
	t.Cleanup(func() { _ = ps.pubsub.Close() })

	hs := bridges.NewHandoverSubscribers(pool, tx, newProductionHierarchyReader(tx), log)
	tasksRepo := tasksadapters.NewWorkItemRepository(pool, tx)
	followLead := taskssubscribers.NewLeadAssignedSubscriber(taskscommand.NewMoveLeadWorkItemsHandler(tasksRepo, tasksadapters.NewLeadOwnershipPG(pool, tx), time.Now), log)
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(pool, tx), time.Now,
		func() notification.ID { return notification.ID(ids.NewV7().String()) })
	s := &handoverStack{}

	var handlers []cqrs.EventHandler
	handlers = append(handlers, identitysubscribers.HandoverResultHandlers(hs.Results)...)
	handlers = append(handlers, crmsubscribers.Handlers(nil, nil, nil, hs.CRM)...)
	handlers = append(handlers, taskssubscribers.Handlers(nil, nil, followLead, hs.Tasks)...)
	handlers = append(handlers, notificationssubscribers.Handlers(notificationssubscribers.NewLeadAssignedSubscriber(create, log), nil, nil, nil, nil,
		notificationssubscribers.NewMemberHandoverSubscriber(create, log), nil, nil, nil)...)
	handlers = append(handlers, cqrs.NewEventHandler("e2e.HandoverCompletions", func(_ context.Context, evt *identityevents.MemberHandoverCompletedV1) error {
		v, _ := s.completions.LoadOrStore(evt.HandoverID, &atomic.Int32{})
		v.(*atomic.Int32).Add(1)
		return nil
	}))
	ps.runRouter(t, handlers)

	s.stop = func() {}
	s.start = func() {
		forwarder, err := messaging.NewOutboxForwarder(pool, ps.pubsub, watermill.NewSlogLogger(log))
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
	f                    e2eFixture
	owner                registeredTenant
	leaver, mate1, mate2 createdMember
	report               createdMember
	leadA, leadB, leadC  string
	remA, remC           string
	taskFree, taskA      string
	taskC                string
}

func newHandoverWorld(t *testing.T, f e2eFixture, name string) handoverWorld {
	t.Helper()
	w := handoverWorld{f: f, owner: f.registerAndLogin(t, name)}
	roleID := func(n string) string { return f.roleIDByName(t, w.owner.AccessToken, n) }
	mk := func(prefix, roleName, manager string) createdMember {
		m := f.createMember(t, w.owner, prefix)
		f.assignRole(t, w.owner.AccessToken, m.membershipID, roleID(roleName))
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+m.membershipID+"/manager", w.owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager}); r.status != http.StatusOK {
			t.Fatalf("link %s: %d %s", prefix, r.status, r.body)
		}
		return m
	}
	w.leaver = mk("leaver", role.SystemRoles.Tenant.TeamLead, w.owner.MembershipID)
	w.mate1 = mk("mate1", role.SystemRoles.Tenant.SalesManager, w.owner.MembershipID)
	w.mate2 = mk("mate2", role.SystemRoles.Tenant.SalesManager, w.owner.MembershipID)
	w.report = mk("report", role.SystemRoles.Tenant.SalesExecutive, w.leaver.membershipID)

	tid := w.owner.TenantID
	w.leadA, w.leadB = f.seedLeadAssignedTo(t, tid, w.leaver.membershipID), f.seedLeadAssignedTo(t, tid, w.leaver.membershipID)
	w.leadC = f.seedLeadAssignedTo(t, tid, w.mate1.membershipID)
	f.seedLeadAssignedTo(t, tid, w.mate1.membershipID) // the colleague is the busier teammate
	w.remA, w.remC = uuid.NewString(), uuid.NewString()
	w.taskFree, w.taskA, w.taskC = uuid.NewString(), uuid.NewString(), uuid.NewString()
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tid, func(ctx context.Context, tx pgx.Tx) error {
		for _, r := range []struct{ id, lead string }{{w.remA, w.leadA}, {w.remC, w.leadC}} {
			if _, err := tx.Exec(ctx, `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
				VALUES ($1, $2, $3, $4, 'manual', 'pending', now() + interval '1 day', now())`, r.id, tid, r.lead, w.leaver.membershipID); err != nil {
				return err
			}
		}
		task := func(id, holder string, lead *string) error {
			_, err := tx.Exec(ctx, `INSERT INTO tasks.work_items (id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at, created_by_membership_id, lead_id)
				VALUES ($1, $2, 'follow_up', 'medium', 'pending', 'Call', $3, $4, now() + interval '1 day', now(), $4, $5)`, id, tid, holder, w.owner.MembershipID, lead)
			return err
		}
		for _, x := range []struct {
			id, holder string
			lead       *string
		}{{w.taskFree, w.leaver.membershipID, nil}, {w.taskA, w.leaver.membershipID, &w.leadA}, {w.taskC, w.leaver.membershipID, &w.leadC}, {uuid.NewString(), w.mate1.membershipID, nil}} {
			if err := task(x.id, x.holder, x.lead); err != nil {
				return err
			}
		}
		// each lead's owner of record, as the lead-assigned events leave it in Tasks
		for _, o := range []struct{ lead, owner string }{{w.leadA, w.leaver.membershipID}, {w.leadB, w.leaver.membershipID}, {w.leadC, w.mate1.membershipID}} {
			if _, err := tx.Exec(ctx, `INSERT INTO tasks.lead_owner (tenant_id, lead_id, assignee_membership_id, assignment_version, assigned_at) VALUES ($1, $2, $3, 0, now())`,
				tid, o.lead, o.owner); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed the leaver's book: %v", err)
	}
	return w
}

// scalar reads one value inside the company's row-level security.
func (w handoverWorld) scalar(t *testing.T, sql string, args ...any) (out string) {
	t.Helper()
	if err := pg.NewTransactor(w.f.Pool).WithinTxPgxTenant(t.Context(), w.owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, sql, args...).Scan(&out)
	}); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return out
}

func (w handoverWorld) handover(t *testing.T) *ports.UserHandoverDto {
	t.Helper()
	u := w.f.getUser(t, w.owner.AccessToken, w.leaver.membershipID)
	return u.Handover
}

const leaverReason = "पुणे शाखा में चली गईं — moved to the Pune office"

func TestE2E_LeaverHandover_TheWholeChainMovesTheWorkAndCompletesOnce(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	stack := startHandoverStack(t, f.Pool, true)
	w := newHandoverWorld(t, f, "wired")
	p := permission.IdentityPermissions
	operator := ids.NewV7().String()
	op := mintOperatorJWTExact(t, f.Issuer, f.persons, operator, []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.RolesView}, false)

	dec := f.doWithHeaders(t, http.MethodPost, "/api/v1/users/"+w.leaver.membershipID+"/deactivate", op, ports.DeactivateUserRequest{
		Reason: leaverReason, Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "auto"}},
	}, scopeHdr(w.owner.TenantID))
	var gone ports.UserDto
	if dec.status != http.StatusOK || json.Unmarshal(dec.body, &gone) != nil || gone.Handover == nil {
		t.Fatalf("deactivate by platform staff: %d %s", dec.status, dec.body)
	}
	hid := uuid.MustParse(gone.Handover.ID)

	waitFor(t, "the hand-over settles", func() bool { h := w.handover(t); return h != nil && h.Status == "done" })
	h := w.handover(t)
	if len(h.Work) != 2 || h.Reports.Moved != 1 || h.Reports.To != w.owner.MembershipID {
		t.Fatalf("hand-over %+v", h)
	}
	for _, r := range h.Work {
		if r.To != w.mate2.membershipID || r.Chosen != "auto" || r.Assigned != 2 || r.Left != 0 {
			t.Errorf("%s: %+v, want both moved to the lighter teammate %s and nothing left", r.Kind, r, w.mate2.membershipID)
		}
	}

	// the work moved: the leads (and the reminder on one) to the lighter teammate; what the leaver held
	// on the colleague's lead to that lead's owner; the task on the leaver's own lead followed its lead
	holder := func(table, id string) string {
		col := map[string]string{"crm.crm_leads": "assignee_membership_id", "crm.reminders": "assigned_to_membership_id", "tasks.work_items": "assigned_to_membership_id"}[table]
		return w.scalar(t, `SELECT `+col+`::text FROM `+table+` WHERE id = $1`, id)
	}
	waitFor(t, "the task on the leaver's lead follows the lead", func() bool { return holder("tasks.work_items", w.taskA) == w.mate2.membershipID })
	for what, c := range map[string]struct{ table, id, want string }{
		"lead A": {"crm.crm_leads", w.leadA, w.mate2.membershipID}, "lead B": {"crm.crm_leads", w.leadB, w.mate2.membershipID},
		"the reminder on lead A": {"crm.reminders", w.remA, w.mate2.membershipID}, "the reminder on the colleague's lead": {"crm.reminders", w.remC, w.mate1.membershipID},
		"the task on no lead": {"tasks.work_items", w.taskFree, w.mate2.membershipID}, "the task on the colleague's lead": {"tasks.work_items", w.taskC, w.mate1.membershipID},
	} {
		if got := holder(c.table, c.id); got != c.want {
			t.Errorf("%s is with %s, want %s", what, got, c.want)
		}
	}

	// every history row of the hand-over carries its id, the reason and the operator (never a member)
	reason := "Left the company: " + leaverReason
	for table, want := range map[string]string{"crm.assignment_history": "2", "crm.reminder_assignment_history": "2", "tasks.work_item_assignment_history": "2"} {
		got := w.scalar(t, `SELECT count(*)::text FROM `+table+` WHERE batch_id = $1 AND reason = $2 AND act_operator_id = $3 AND assigned_by_membership_id IS NULL`, hid, reason, operator)
		if got != want {
			t.Errorf("%s: %s rows of the hand-over stamped with the operator and the reason, want %s", table, got, want)
		}
	}

	// one completion, whatever the order the two results arrived in, and the digests
	waitFor(t, "the completion", func() bool { return stack.completed(hid) == 1 })
	time.Sleep(300 * time.Millisecond) // arch-test:wait-justified — a settle window: a second completion would arrive by now
	if n := stack.completed(hid); n != 1 {
		t.Fatalf("%d completions, want exactly 1", n)
	}
	notices := func(who, category string) int {
		n := w.scalar(t, `SELECT count(*)::text FROM notifications.notifications WHERE recipient_membership_id = $1 AND category = $2`, who, category)
		return map[string]int{"0": 0, "1": 1, "2": 2, "3": 3}[n]
	}
	waitFor(t, "the receiver's digests", func() bool { return notices(w.mate2.membershipID, "member_handover") == 2 })
	if n := notices(w.mate2.membershipID, "lead_assigned"); n != 0 {
		t.Errorf("the receiver got %d lead batch notices; a hand-over is told by its digest only", n)
	}
	if n := notices(w.report.membershipID, "member_handover"); n != 1 {
		t.Errorf("the moved report got %d notices, want 1 (a new manager)", n)
	}
}

func TestE2E_LeaverHandover_AStalledHandoverNeedsAttentionAndARetryFinishesIt(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	stack := startHandoverStack(t, f.Pool, false) // the worker is down: nothing reports
	w := newHandoverWorld(t, f, "stalled")

	dec := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+w.leaver.membershipID+"/deactivate", w.owner.AccessToken, ports.DeactivateUserRequest{
		Reason: "resigned", Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "member", MembershipID: w.mate2.membershipID}},
	})
	var gone ports.UserDto
	if dec.status != http.StatusOK || json.Unmarshal(dec.body, &gone) != nil || gone.Handover == nil || gone.Handover.Status != "running" {
		t.Fatalf("deactivate: %d %s", dec.status, dec.body)
	}
	retry := func() httpResp {
		return f.authedJSON(t, http.MethodPost, "/api/v1/users/"+w.leaver.membershipID+"/handover-retries", w.owner.AccessToken, nil)
	}
	if r := retry(); r.status != http.StatusOK || w.handover(t).Status != "running" {
		t.Fatalf("a retry while running: %d %s, want the member as is", r.status, r.body)
	}

	// a quarter of an hour passes with no report
	dsn, _ := ownerDSNs.Load(f.Pool)
	conn, err := pgx.Connect(t.Context(), dsn.(string))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if _, err := conn.Exec(t.Context(), `UPDATE identity.member_handovers SET created_at = now() - interval '20 minutes' WHERE id = $1`, gone.Handover.ID); err != nil {
		t.Fatalf("age the hand-over: %v", err)
	}
	if s := w.handover(t).Status; s != "needs_attention" {
		t.Fatalf("status %q, want needs_attention", s)
	}
	var listed ports.ListUsersResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/users?status=inactive", w.owner.AccessToken, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &listed) != nil ||
		!slices.ContainsFunc(listed.Users, func(u ports.UserDto) bool { return u.Handover != nil && u.Handover.Status == "needs_attention" }) {
		t.Fatalf("the Team list does not flag the stalled hand-over: %s", r.body)
	}

	// the worker is back; the retry re-sends the plan and the hand-over settles once
	stack.start()
	r := retry()
	var after ports.UserDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &after) != nil || after.Handover.Status != "running" {
		t.Fatalf("retry: %d %s, want running again", r.status, r.body)
	}
	waitFor(t, "the retried hand-over settles", func() bool { h := w.handover(t); return h != nil && h.Status == "done" })
	hid := uuid.MustParse(gone.Handover.ID)
	waitFor(t, "the completion", func() bool { return stack.completed(hid) == 1 })
	if got := w.scalar(t, `SELECT assignee_membership_id::text FROM crm.crm_leads WHERE id = $1`, w.leadA); got != w.mate2.membershipID {
		t.Errorf("lead A is with %s, want the named member", got)
	}
	if got := w.scalar(t, `SELECT count(*)::text FROM identity.member_handover_retries WHERE handover_id = $1 AND created_by_membership_id = $2`, hid, w.owner.MembershipID); got != "1" {
		t.Errorf("%s retry rows, want the one that re-sent the plan", got)
	}
}
