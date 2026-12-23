//go:build integration

package hosttest

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func importCreditsApplyPath(importID uuid.UUID) string {
	return "/api/v1/orders/imports/" + importID.String() + "/credit-applications"
}

func (w *OpeningReceivablesWorld) Confirm(t *testing.T, tok string, importID uuid.UUID, commandID, fingerprint string) HttpResp {
	t.Helper()
	return w.F.DoWithHeaders(t, http.MethodPost, importCreditsApplyPath(importID), tok, ordersports.ApplyImportCreditsRequest{Fingerprint: fingerprint},
		map[string]string{"X-Command-Id": commandID})
}

// openingOwes is what the opening bill numbered number owes now (GET /orders/opening-receivables/{id}).
func (w *OpeningReceivablesWorld) OpeningOwes(t *testing.T, tok, number string) int64 {
	t.Helper()
	id := OpeningIDs(t, w.F, w.Owner.TenantID)[number]
	r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+id, tok, nil)
	w.F.WantStatus(t, "read opening "+number, r, http.StatusOK)
	return DecodeInto[ordersports.OpeningReceivableDto](t, r.Body).OutstandingPaise
}

func (w *OpeningReceivablesWorld) Applications(t *testing.T) int {
	t.Helper()
	return int(OwnerRead(t, w.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountCreditApplicationsOfTenant(ctx, w.Owner.TenantID)
	}))
}

// addCustomer lands a second imported customer of the world, assigned to the member, under the import key.
func (w *OpeningReceivablesWorld) AddCustomer(t *testing.T, key, assignee string) string {
	t.Helper()
	lead := w.F.SeedLeadAssignedTo(t, w.Owner.TenantID, assignee)
	origin, err := bulkimport.NewOrigin(uuid.New(), key)
	if err != nil {
		t.Fatal(err)
	}
	thirty := 30
	account, err := customeraccount.NewImported(tenancy.ID(w.Owner.TenantID), lead, &thirty, nil, origin, memberid.ID(w.Owner.MembershipID), uuid.Nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := ordersadapters.NewCustomerAccountRepository(w.F.Pool, pg.NewTransactor(w.F.Pool)).
		AddMany(t.Context(), tenancy.ID(w.Owner.TenantID), []*customeraccount.Account{account}); err != nil {
		t.Fatalf("land the customer account: %v", err)
	}
	return lead
}

// seedBigImport posts one import of n customers as the schema owner (foreign keys off: the confirm, not the import, is
// under test): per customer an on-account credit of 10.00 and two bills of 6.00, with their receivables.
func (w *OpeningReceivablesWorld) SeedBigImport(t *testing.T, importID uuid.UUID, n int) {
	t.Helper()
	OwnerDo(t, w.F.Pool, func(conn *pgx.Conn) error {
		return w.seedBig(t, conn, importID, n)
	})
}

func (w *OpeningReceivablesWorld) seedBig(t *testing.T, conn *pgx.Conn, importID uuid.UUID, n int) error {
	t.Helper()
	q := stddb.New(conn)
	if err := q.ReplicaRole(t.Context()); err != nil {
		return err
	}
	if err := q.SeedBigImportOpenings(t.Context(), stddb.SeedBigImportOpeningsParams{TenantID: w.Owner.TenantID, ImportID: importID.String(), MemberID: w.Owner.MembershipID, Customers: int32(n)}); err != nil {
		return fmt.Errorf("seed the import: %w", err)
	}
	if err := q.SeedBigImportReceivables(t.Context(), stddb.SeedBigImportReceivablesParams{TenantID: w.Owner.TenantID, MemberID: w.Owner.MembershipID, Customers: int32(n)}); err != nil {
		return fmt.Errorf("seed the import: %w", err)
	}
	return nil
}
