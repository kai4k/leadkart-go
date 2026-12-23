//go:build integration

package hosttest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

const openingReceivablesBulkPath = "/api/v1/orders/opening-receivables/bulk"

// openingReceivablesWorld is a fresh company with a CRM customer whose account (C1, 30 days) an earlier
// import landed, and the import log running (the inbox projection and the log lines come from the outbox).
type OpeningReceivablesWorld struct {
	F          HTTPFixture
	Owner      RegisteredTenant
	CustomerC1 string
}

func NewOpeningReceivablesWorld(t *testing.T, prefix string) *OpeningReceivablesWorld {
	t.Helper()
	f, _ := NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		apps := host.WireImporting(DepsOf(pool, time.Now))
		return host.WireCrm(DepsOf(pool, time.Now)), apps.Orders, []host.ServerOption{host.WithPurchase(apps.Purchase), host.WithImports(apps.Imports)}
	})
	RunImportLog(t, f)
	owner := f.RegisterAndLogin(t, prefix)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken,
		crmports.CreateLeadRequest{ContactName: "Sharma Medicals", PhoneE164: UniquePhone(), Pincode: "452001", StateCode: "23"})
	var lead crmports.CreateLeadResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &lead) != nil {
		t.Fatalf("create lead: %d %s", r.Status, r.Body)
	}
	origin, err := bulkimport.NewOrigin(uuid.New(), "C1")
	if err != nil {
		t.Fatal(err)
	}
	thirty := 30
	account, err := customeraccount.NewImported(tenancy.ID(owner.TenantID), lead.ID, &thirty, nil, origin, memberid.ID(owner.MembershipID), uuid.Nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	accounts := ordersadapters.NewCustomerAccountRepository(f.Pool, pg.NewTransactor(f.Pool))
	if err := accounts.AddMany(t.Context(), tenancy.ID(owner.TenantID), []*customeraccount.Account{account}); err != nil {
		t.Fatalf("land the customer account: %v", err)
	}
	return &OpeningReceivablesWorld{F: f, Owner: owner, CustomerC1: lead.ID}
}

func (w *OpeningReceivablesWorld) Send(t *testing.T, dryRun bool, importID uuid.UUID, commandID string, rows ...orderscommand.ImportOpeningReceivableRow) HttpResp {
	t.Helper()
	return w.F.DoWithHeaders(t, http.MethodPost, openingReceivablesBulkPath, w.Owner.AccessToken, bulkimport.LandingRequest[orderscommand.ImportOpeningReceivableRow]{
		DryRun: dryRun, ImportID: importID, FileName: "open-bills.xlsx", LastChunk: true, Rows: rows,
	}, map[string]string{"X-Command-Id": commandID, "X-Forwarded-For": "198.51.100.18"})
}

func (w *OpeningReceivablesWorld) Commit(t *testing.T, importID uuid.UUID, rows ...orderscommand.ImportOpeningReceivableRow) LandedAnswer {
	t.Helper()
	r := w.Send(t, false, importID, uuid.NewString(), rows...)
	w.F.WantStatus(t, "commit", r, http.StatusOK)
	return DecodeInto[LandedAnswer](t, r.Body)
}

func (w *OpeningReceivablesWorld) Receivables(t *testing.T) int {
	t.Helper()
	return int(OwnerRead(t, w.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountOpeningReceivablesOfTenant(ctx, w.Owner.TenantID)
	}))
}
