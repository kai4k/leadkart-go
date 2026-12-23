//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request HTTP uses
// t.Context().
//

// Integration todo 5 (controller ruling on RG2-I2): no cross-schema foreign key (ADR 0001); the
// note's lead is held by NOT NULL (TestMigration_DispatchNotesCustomerLead), the aggregate
// (consignmentnote: a zero or non-UUID lead is refused) and the write paths. The packed-event path
// is proved in ports/subscribers (TestOrderPackedIngestor_HappyPath: the note's lead is the event's;
// _RejectsMissingIDs: a missing one is refused); this proves the HTTP create: the lead the route
// stores is the order's own.

package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/dispatchtest"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_Dispatch_AManualNoteCarriesItsOrdersCustomerLead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "notelead")
	tok := owner.AccessToken
	orderID := hosttest.InvoicedOrderID(t, f, tok, "NOTE-LEAD")

	var order ordersports.OrderDto
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID, tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &order) != nil {
		t.Fatalf("read order: %d %s", r.Status, r.Body)
	}
	if order.CustomerLeadID == "" {
		t.Fatal("the order names no customer lead")
	}
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
		OrderID: orderID, CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1000,
	})
	var created dispatchports.CreateConsignmentNoteResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("create note: %d %s", r.Status, r.Body)
	}

	var lead string
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(owner.TenantID), func(ctx context.Context, tx pgx.Tx) error {
		n, err := dispatchtest.NoteByID(ctx, tx, created.ConsignmentNoteID)
		lead = pgconv.UUIDFromPg(n.CustomerLeadID).String()
		return err
	}); err != nil {
		t.Fatalf("read the note: %v", err)
	}
	if lead != order.CustomerLeadID {
		t.Fatalf("the note's customer lead is %s, want its order's %s", lead, order.CustomerLeadID)
	}
}
