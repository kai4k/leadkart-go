// Package jobs holds CRM background-job workers per ADR 0010 (river).
//
// Per ADR 0047 boundary discipline: this package may NOT import
// internal/crm/adapters/db, pgx, pgxpool, pgtype, or
// internal/crm/adapters. Workers declare a CONSUMER-side Reader
// interface and the composition root wires a concrete pg-backed impl
// from internal/crm/adapters/ at boot time.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// MatureLeadThreshold is the BRD §4.7 cutoff ("Threshold fixed at 3 months"): a converted lead whose
// last order is older than this, or that never ordered and converted longer ago, is due a reorder follow-up.
const MatureLeadThreshold = 90 * 24 * time.Hour

// MatureLeadScanInterval is the periodic run cadence. Daily at 03:00
// UTC per the slice brief — once a day matches the BRD's notification
// cadence without noising operator dashboards.
const MatureLeadScanInterval = 24 * time.Hour

// MatureLeadScanLimit is the batch size of the scan; one run reads batches until none is left.
const MatureLeadScanLimit = 1000

// MatureLeadCandidate is the per-lead payload the [LeadScanner]
// returns. Strictly typed at this boundary — the concrete pg-backed
// reader in internal/crm/adapters/ converts sqlc rows into this VO.
type MatureLeadCandidate struct {
	TenantID               tenancy.ID
	LeadID                 crmlead.ID
	AssignedToMembershipID string
	ConvertedAt            time.Time
	// LastRaisedAt is when the lead's latest reorder reminder was raised; zero when it never was.
	LastRaisedAt time.Time
}

// LastOrderReader is the read of Orders this worker needs (ADR 0085), bound in the host.
type LastOrderReader interface {
	// LastOrderDates answers when each of the leads last ordered; a lead that never ordered is absent.
	LastOrderDates(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]time.Time, error)
}

// LeadScanner is the consumer-side interface the [MatureLeadScanJob]
// depends on. The composition root wires a concrete pg-backed
// implementation from internal/crm/adapters/ at boot.
type LeadScanner interface {
	// MatureLeads returns up to `limit` converted leads, without a pending reorder reminder, whose converted_at
	// predates `cutoff` and which sort after `after` (the zero value starts from the beginning). Runs cross-tenant under
	// TxScopePlatform so the scanner doesn't have to know the tenant
	// list up-front. The returned slice carries the per-lead
	// tenant_id; the worker dispatches the CreateReminderCommand
	// per-row under the correct scope.
	MatureLeads(ctx context.Context, cutoff time.Time, after MatureLeadCandidate, limit int) ([]MatureLeadCandidate, error)
}

// MatureLeadScanJob is the [river.JobArgs] payload. Empty by design —
// the job carries no per-row state; one run handles the entire scan.
// Periodic scheduling is set up by cmd/worker via river.NewPeriodicJob.
type MatureLeadScanJob struct{}

// Kind returns the river-stable job kind. Never rename — pre-existing
// scheduled jobs in the queue would orphan.
func (MatureLeadScanJob) Kind() string { return "crm.mature_lead_scan" }

// MatureLeadScanWorker is the [river.Worker] for [MatureLeadScanJob].
// Reuses [command.CreateReminderHandler] for the per-row reminder
// creation — the partial unique index on (tenant_id, lead_id) WHERE
// type='mature_lead' AND state='pending' guarantees the scan is
// idempotent against already-minted reminders.
type MatureLeadScanWorker struct {
	river.WorkerDefaults[MatureLeadScanJob]
	scanner LeadScanner
	orders  LastOrderReader
	create  command.CreateReminderHandler
	log     *slog.Logger
	now     func() time.Time
	dir     Directory
}

// WithCustody makes the scan write a leaver's reminder to their effective manager (ADR 0076 L4):
// the row keeps the leaver as assignee and names the manager as responsible. Without it the scan
// writes the assignee only.
func (w *MatureLeadScanWorker) WithCustody(dir Directory) *MatureLeadScanWorker {
	w.dir = dir
	return w
}

// NewMatureLeadScanWorker wires the worker. All args required.
// `now` is the injected clock per the clock-injection refactor; nil →
// time.Now.
func NewMatureLeadScanWorker(scanner LeadScanner, orders LastOrderReader, create command.CreateReminderHandler, log *slog.Logger, now func() time.Time) *MatureLeadScanWorker {
	if orders == nil {
		panic("jobs: NewMatureLeadScanWorker requires non-nil orders")
	}
	if scanner == nil {
		panic("jobs: NewMatureLeadScanWorker scanner required")
	}
	if log == nil {
		panic("jobs: NewMatureLeadScanWorker log required")
	}
	if now == nil {
		panic("jobs: NewMatureLeadScanWorker now required")
	}
	return &MatureLeadScanWorker{
		scanner: scanner,
		orders:  orders,
		create:  create,
		log:     log,
		now:     now,
	}
}

// Work runs the scan + dispatches a CreateReminderCommand per matching
// lead. Errors from individual reminder writes are logged + skipped
// (not propagated to River) so one malformed row does not block the
// rest of the batch; the river-level error log is reserved for the
// scan query itself.
func (w *MatureLeadScanWorker) Work(ctx context.Context, _ *river.Job[MatureLeadScanJob]) error {
	now := w.now()
	cutoff := now.Add(-MatureLeadThreshold)
	scanned := 0
	created := 0
	duplicates := 0
	failures := 0
	due := now.Add(MatureLeadThreshold) // give the assignee a window equal to the threshold to act
	var cust *custodian
	if w.dir != nil {
		cust = newCustodian(w.dir)
	}
	var after MatureLeadCandidate
	for {
		candidates, err := w.scanner.MatureLeads(ctx, cutoff, after, MatureLeadScanLimit)
		if err != nil {
			return fmt.Errorf("crm mature-lead scan: %w", err)
		}
		scanned += len(candidates)
		lastOrders, err := w.lastOrderDates(ctx, candidates)
		if err != nil {
			return fmt.Errorf("crm mature-lead scan: last orders: %w", err)
		}
		for _, c := range candidates {
			// The quiet spell starts at the last order, or at conversion for a customer who never ordered.
			// One reminder per spell: a newer order starts the next.
			lastOrder := lastOrders[c.LeadID.String()]
			quietSince := c.ConvertedAt
			if !lastOrder.IsZero() {
				quietSince = lastOrder
			}
			if !quietSince.Before(cutoff) || (!c.LastRaisedAt.IsZero() && !c.LastRaisedAt.Before(quietSince)) {
				continue
			}
			var responsible string
			if cust != nil { // ADR 0076 L4: a leaver's reminder is written to their manager, on the row
				if responsible, err = cust.responsible(ctx, c.TenantID, c.AssignedToMembershipID); err != nil {
					w.log.ErrorContext(ctx, "crm mature-lead scan: custody lookup",
						"lead_id", c.LeadID.String(), "tenant_id", c.TenantID.String(), "err", err)
					failures++
					continue
				}
			}
			out, err := w.create.Handle(ctx, command.CreateReminderCommand{
				TenantID:                c.TenantID,
				LeadID:                  c.LeadID,
				AssignedToMembershipID:  c.AssignedToMembershipID,
				ResponsibleMembershipID: responsible,
				Type:                    reminder.TypeMatureLead,
				DueAt:                   due,
				Notes:                   reorderNotes(c.ConvertedAt, lastOrder),
			})
			switch {
			case err == nil && out.AlreadyExisted:
				duplicates++
			case err == nil:
				created++
			case errors.Is(err, command.ErrLeadNotFound):
				// Lead disappeared between scan + reminder write. Benign —
				// the row was deleted or moved tenant. Log + skip.
				w.log.WarnContext(ctx, "crm mature-lead scan: lead disappeared mid-run",
					"lead_id", c.LeadID.String(), "tenant_id", c.TenantID.String())
				failures++
			default:
				w.log.ErrorContext(ctx, "crm mature-lead scan: create reminder",
					"lead_id", c.LeadID.String(), "tenant_id", c.TenantID.String(),
					"err", err)
				failures++
			}
		}
		if len(candidates) < MatureLeadScanLimit {
			break
		}
		after = candidates[len(candidates)-1]
	}
	w.log.InfoContext(ctx, "crm mature-lead scan complete",
		"cutoff", cutoff.Format(time.RFC3339),
		"scanned", scanned,
		"created", created,
		"duplicates", duplicates,
		"failures", failures,
	)
	return nil
}

// lastOrderDates asks Orders once per company in the batch.
func (w *MatureLeadScanWorker) lastOrderDates(ctx context.Context, candidates []MatureLeadCandidate) (map[string]time.Time, error) {
	byTenant := map[tenancy.ID][]string{}
	for _, c := range candidates {
		byTenant[c.TenantID] = append(byTenant[c.TenantID], c.LeadID.String())
	}
	out := map[string]time.Time{}
	for tenantID, leadIDs := range byTenant {
		dates, err := w.orders.LastOrderDates(ctx, tenantID, leadIDs)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, dates)
	}
	return out, nil
}

func reorderNotes(convertedAt, lastOrder time.Time) string {
	if lastOrder.IsZero() {
		return "reorder follow-up: converted " + convertedAt.Format(time.DateOnly) + "; no order yet"
	}
	return "reorder follow-up: last order " + lastOrder.Format(time.DateOnly) + "; none since"
}
