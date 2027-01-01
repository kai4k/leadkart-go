package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/jobs"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// DrugLicenceExpiryRepository is the pgx/sqlc-backed [jobs.ExpiringDrugLicences]. The scan is a platform read;
// the event is written under the tenant scope (TxScopeTenant semantics: WithinTxPgxTenant binds the RLS GUC).
type DrugLicenceExpiryRepository struct {
	tx *pg.Transactor
}

// NewDrugLicenceExpiryRepository wires the repository.
func NewDrugLicenceExpiryRepository(tx *pg.Transactor) *DrugLicenceExpiryRepository {
	if tx == nil {
		panic("adapters: NewDrugLicenceExpiryRepository transactor required")
	}
	return &DrugLicenceExpiryRepository{tx: tx}
}

var _ jobs.ExpiringDrugLicences = (*DrugLicenceExpiryRepository)(nil)

// ListExpiring reads across companies.
func (r *DrugLicenceExpiryRepository) ListExpiring(ctx context.Context, from, to time.Time) ([]jobs.ExpiringDrugLicence, error) {
	var out []jobs.ExpiringDrugLicence
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := db.New(tx).ListExpiringDrugLicences(ctx, db.ListExpiringDrugLicencesParams{FromDay: pgconv.PgDate(from), ToDay: pgconv.PgDate(to)})
		if err != nil {
			return fmt.Errorf("drug licence expiry repo: list: %w", err)
		}
		out = make([]jobs.ExpiringDrugLicence, len(rows))
		for i, row := range rows {
			out[i] = jobs.ExpiringDrugLicence{TenantID: pgconv.UUIDFromPg(row.TenantID), LicenceID: pgconv.UUIDFromPg(row.ID),
				Number: row.Number, ValidTo: pgconv.TimeFromPgDate(row.ValidTo)}
		}
		return nil
	})
	return out, err
}

// Emit writes the event to the outbox under its company's scope.
func (r *DrugLicenceExpiryRepository) Emit(ctx context.Context, evt integrationevents.DrugLicenceExpiringV1) error {
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(evt.TenantIDClaim.String()), func(ctx context.Context, tx pgx.Tx) error {
		return writeOutboxEvents(ctx, tx, evt.TenantIDClaim, []integrationevents.Event{evt})
	})
}
