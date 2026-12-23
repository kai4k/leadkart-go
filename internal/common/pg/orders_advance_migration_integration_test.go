//go:build integration

// arch-test:no-timeout-needed — every call uses a context bounded in openingMigrationDB against a per-test container whose
// startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: the constraint under test is only reachable by writing the
// rows the aggregate would never write.
package pg_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

const ordersOrderAdvance = 20261229030001

// A waived advance names its override reason, and the advance due is never negative.
func TestOrdersAdvanceMigration_WaivedNeedsAnOverrideReason(t *testing.T) {
	t.Parallel()
	ctx, db, _ := openingMigrationDB(t, ordersOrderAdvance)
	orderID, tenantID, actor := uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	replicaExec(ctx, t, db, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
		subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
		company_state_code, place_of_supply, round_off_rule)
		VALUES ($1, $2, $3, $4, 'confirmed', '[]'::jsonb, 1000, 0, 1000, $5, $6, 1, $6, '29', '29', false)`,
		orderID, tenantID, uuid.NewString(), uuid.NewString(), at, actor)

	for name, set := range map[string]string{
		"waived without a reason":  `advance_waived = true`,
		"waived with an empty one": `advance_waived = true, credit_override_reason = ''`,
		"a negative advance due":   `advance_required_paise = -1`,
	} {
		var pgErr *pgconn.PgError
		if _, err := db.ExecContext(ctx, `UPDATE orders.orders SET `+set+` WHERE id = $1`, orderID); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Errorf("%s: %v, want a check violation (23514)", name, err)
		}
	}
}
