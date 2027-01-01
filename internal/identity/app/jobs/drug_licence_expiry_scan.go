package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// drugLicenceNoticeDays is how long before its end, and after it, a licence is announced.
const drugLicenceNoticeDays = 30

// ExpiringDrugLicence is an active licence ending inside the notice window.
type ExpiringDrugLicence struct {
	TenantID  uuid.UUID
	LicenceID uuid.UUID
	Number    string
	ValidTo   time.Time
}

// ExpiringDrugLicences is the scan's read and emit port.
type ExpiringDrugLicences interface {
	// ListExpiring lists every company's active licences whose last valid day is in [from, to].
	ListExpiring(ctx context.Context, from, to time.Time) ([]ExpiringDrugLicence, error)
	Emit(ctx context.Context, evt integrationevents.DrugLicenceExpiringV1) error
}

// DrugLicenceExpiryScanJob announces the drug licences lapsing or lapsed.
//
// river:idempotent — consumers act once per licence, end date and stage.
type DrugLicenceExpiryScanJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (DrugLicenceExpiryScanJob) Kind() string { return "identity.drug_licence_expiry_scan" }

// DrugLicenceExpiryScanWorker runs [DrugLicenceExpiryScanJob].
type DrugLicenceExpiryScanWorker struct {
	river.WorkerDefaults[DrugLicenceExpiryScanJob]
	repo ExpiringDrugLicences
	log  *slog.Logger
	now  func() time.Time
}

// NewDrugLicenceExpiryScanWorker wires the worker.
func NewDrugLicenceExpiryScanWorker(repo ExpiringDrugLicences, log *slog.Logger, now func() time.Time) *DrugLicenceExpiryScanWorker {
	if repo == nil || log == nil || now == nil {
		panic("identity jobs: NewDrugLicenceExpiryScanWorker repo, log and now required")
	}
	return &DrugLicenceExpiryScanWorker{repo: repo, log: log, now: now}
}

// Work announces each licence in the window; one licence's failure is logged and does not stop the others.
func (w *DrugLicenceExpiryScanWorker) Work(ctx context.Context, _ *river.Job[DrugLicenceExpiryScanJob]) error {
	at := w.now().UTC()
	today := companylicence.BusinessDay(at)
	rows, err := w.repo.ListExpiring(ctx, today.AddDate(0, 0, -drugLicenceNoticeDays), today.AddDate(0, 0, drugLicenceNoticeDays))
	if err != nil {
		return fmt.Errorf("drug licence expiry scan: %w", err)
	}
	for _, l := range rows {
		if err := w.repo.Emit(ctx, integrationevents.DrugLicenceExpiringV1{
			TenantIDClaim: l.TenantID, LicenceID: l.LicenceID, Number: l.Number, ValidTo: l.ValidTo,
			Expired: today.After(l.ValidTo), OccurredAtUTC: at,
		}); err != nil {
			w.log.ErrorContext(ctx, "drug licence expiry scan: licence failed",
				"tenant_id", l.TenantID.String(), "licence_id", l.LicenceID.String(), "err", err)
		}
	}
	return nil
}
