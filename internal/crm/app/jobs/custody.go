package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// responsible_membership_id is a DERIVED PROJECTION, not a business fact (ADR 0076 H5 as amended):
// the effective manager is still computed from the reporting tree, and this column caches that
// answer on the pending reminder so "my reminders" (?responsible=me) is one indexed read
// (idx_crm_reminders_pending_responsible_due) instead of a tree walk per leaver. It is refreshed by
// the writers below, carries no domain event (nothing downstream reacts to it) and is never
// attribution: the assignee, creator and history rows are untouched.
//
// Reminder custody (ADR 0076 L4). Until a leaver's records are reassigned, their accountable owner
// is the leaver's effective manager, the nearest active member above them. For a pending reminder
// that owner is written on the reminder row itself (responsible_membership_id); the assignee column
// is never touched, so the trail still reads "X's reminder". Two writers keep it true: the
// mature-lead scan (at creation) and [ReminderCustodyWorker] (when a member leaves, returns, or
// their manager changes). Reassigning the lead clears it (AssignLead moves the reminder).

// Directory is the part of the reporting tree reminder custody needs. The composition root binds
// it to the shared tree reader (common/hierarchy/hierarchypg); this package may not read
// Identity's schema.
type Directory interface {
	// InactiveMemberIDs lists the company's members who have left.
	InactiveMemberIDs(ctx context.Context, tenantID tenancy.ID) ([]string, error)
	// EffectiveManager is the nearest active member above memberID ("" when nobody is).
	EffectiveManager(ctx context.Context, tenantID tenancy.ID, memberID string) (string, error)
}

// custodian answers "who is responsible for this member's reminders" for one run, reading each
// company's leavers once and each leaver's manager once.
type custodian struct {
	dir      Directory
	inactive map[tenant.ID]map[string]bool
	manager  map[string]string // key tenant|member
}

func newCustodian(dir Directory) *custodian {
	return &custodian{dir: dir, inactive: map[tenant.ID]map[string]bool{}, manager: map[string]string{}}
}

// responsible is "" while assignee is active, else the assignee's effective manager.
func (c *custodian) responsible(ctx context.Context, tid tenant.ID, assignee string) (string, error) {
	left, ok := c.inactive[tid]
	if !ok {
		ids, err := c.dir.InactiveMemberIDs(ctx, tenancy.ID(tid))
		if err != nil {
			return "", fmt.Errorf("crm custody: list the leavers of %s: %w", tid, err)
		}
		left = make(map[string]bool, len(ids))
		for _, id := range ids {
			left[id] = true
		}
		c.inactive[tid] = left
	}
	if !left[assignee] {
		return "", nil
	}
	key := tid.String() + "|" + assignee
	if m, ok := c.manager[key]; ok {
		return m, nil
	}
	m, err := c.dir.EffectiveManager(ctx, tenancy.ID(tid), assignee)
	if err != nil {
		return "", fmt.Errorf("crm custody: manager of %s: %w", assignee, err)
	}
	c.manager[key] = m
	return m, nil
}

// ReminderCustodyInterval is how often the sweep runs: a leaver's reminders reach their manager
// within the hour.
const ReminderCustodyInterval = time.Hour

// PendingHolder is one (company, assignee) that holds pending reminders, with the stand-in the
// rows carry now ("" = none).
type PendingHolder struct {
	TenantID    tenant.ID
	Assignee    string
	Responsible string
}

// CustodyStore is what the sweep reads and writes. The pg-backed implementation lives in
// internal/crm/adapters.
type CustodyStore interface {
	// PendingHolders lists every distinct (company, assignee, current stand-in) of the pending
	// reminders, across companies.
	PendingHolders(ctx context.Context) ([]PendingHolder, error)
	// SetResponsible sets the stand-in of every pending reminder the assignee holds in one
	// company ("" clears it) and reports how many rows changed. Reminders only ever change
	// their responsible column here: never the assignee, never a finished reminder.
	SetResponsible(ctx context.Context, tenantID tenant.ID, assignee, responsible string) (int, error)
}

// ReminderCustodyJob is the [river.JobArgs] payload; empty by design.
type ReminderCustodyJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (ReminderCustodyJob) Kind() string { return "crm.reminder_custody" }

// ReminderCustodyWorker is the [river.Worker] of the custody sweep.
type ReminderCustodyWorker struct {
	river.WorkerDefaults[ReminderCustodyJob]
	store CustodyStore
	dir   Directory
	log   *slog.Logger
}

// NewReminderCustodyWorker wires the worker. All args required.
func NewReminderCustodyWorker(store CustodyStore, dir Directory, log *slog.Logger) *ReminderCustodyWorker {
	if store == nil || dir == nil || log == nil {
		panic("jobs: NewReminderCustodyWorker store, directory and log required")
	}
	return &ReminderCustodyWorker{store: store, dir: dir, log: log}
}

// Work makes every pending reminder's stand-in match its assignee's status. A failure on one
// assignee is logged and skipped so the rest still settle; the failure to read the holders fails the
// job so river retries it.
func (w *ReminderCustodyWorker) Work(ctx context.Context, _ *river.Job[ReminderCustodyJob]) error {
	holders, err := w.store.PendingHolders(ctx)
	if err != nil {
		return fmt.Errorf("crm reminder custody: list pending holders: %w", err)
	}
	cust := newCustodian(w.dir)
	changed := 0
	for _, h := range holders {
		want, err := cust.responsible(ctx, h.TenantID, h.Assignee)
		if err != nil {
			w.log.ErrorContext(ctx, "crm reminder custody: skipped an assignee", "tenant_id", h.TenantID.String(), "assignee", h.Assignee, "err", err)
			continue
		}
		if want == h.Responsible {
			continue
		}
		n, err := w.store.SetResponsible(ctx, h.TenantID, h.Assignee, want)
		if err != nil {
			w.log.ErrorContext(ctx, "crm reminder custody: write failed", "tenant_id", h.TenantID.String(), "assignee", h.Assignee, "err", err)
			continue
		}
		changed += n
	}
	if changed > 0 {
		w.log.InfoContext(ctx, "crm reminder custody: stand-ins updated", "reminders", changed)
	}
	return nil
}
