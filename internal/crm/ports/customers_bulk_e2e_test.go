//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the forwarder stops with the test.
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox forwarder on the real clock.

package ports_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importsinbox "github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// The customers import (CRM's own kind, design 2026-12-12 §4.3) through the real public chain and Postgres:
// POST /api/v1/crm/customers/bulk, the lead it lands, and the import log's line.

func newCustomersWorld(t *testing.T) (hosttest.E2eFixture, hosttest.RegisteredTenant) {
	t.Helper()
	pool := hosttest.StartWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	wiring, err := host.WireIdentity(host.NewHostDeps(pool, hosttest.NewTestHybridCache(t), nil, time.Now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	mw, err := host.BuildPublicChain(cfg, hosttest.SilentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	if err != nil {
		t.Fatalf("buildPublicChain: %v", err)
	}
	imports := host.WireImports(hosttest.DepsOf(pool, time.Now))
	srv := httptest.NewServer(mw(host.NewServer(hosttest.SilentLogger(), wiring.App, host.WirePlatform(hosttest.DepsOf(pool, time.Now)), host.WireInventory(hosttest.DepsOf(pool, nil)), host.WireCrm(hosttest.DepsOf(pool, time.Now)),
		host.WireTasks(hosttest.DepsOf(pool, nil)), host.WireDispatch(hosttest.DepsOf(pool, nil)), host.WireOrders(hosttest.DepsOf(pool, nil)), host.WireNotifications(hosttest.DepsOf(pool, nil)), host.WireCompanySettings(hosttest.DepsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		host.WithImports(imports), host.WithBulkImports(wiring.BulkImport))))
	t.Cleanup(srv.Close)
	f := hosttest.E2eFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, App: wiring.App, Persons: wiring.Persons, Stamps: wiring.StampCache}
	return f, f.RegisterAndLogin(t, "custbulk")
}

func sendCustomers(t *testing.T, f hosttest.E2eFixture, token string, req bulkimport.LandingRequest[crmcommand.ImportCustomerRow]) hosttest.LandedAnswer {
	t.Helper()
	r := f.DoWithHeaders(t, http.MethodPost, hosttest.CustomersBulkURL, token, req,
		map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.21"})
	f.WantStatus(t, hosttest.CustomersBulkURL, r, http.StatusOK)
	out := hosttest.DecodeInto[hosttest.LandedAnswer](t, r.Body)
	if len(out.Results) != len(req.Rows) {
		t.Fatalf("results = %d, want %d: %s", len(out.Results), len(req.Rows), r.Body)
	}
	return out
}

func TestE2E_CustomersBulk_DryRunThenCommitThenRerun(t *testing.T) {
	t.Parallel()
	f, owner := newCustomersWorld(t)
	hosttest.RunImportLog(t, f)
	token := owner.AccessToken
	rows := []crmcommand.ImportCustomerRow{
		{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345", Pincode: "302001", AddressLine1: "Shop 4", State: "Rajasthan",
			OwnerEmail: owner.Email}, // lane OW: the admin owns it, so it lands complete
		{Key: "C2", Name: "Gupta Pharma"},
		{Key: "C3", Name: "Clash Co", Phone: "9829012345"},
		{Key: "", Name: "No key"},
	}
	want := []bulkimport.State{"created", "incomplete", "incomplete", "to_fix"}

	dry := sendCustomers(t, f, token, bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{DryRun: true, FileName: "customers.xlsx", LastChunk: true, Rows: rows})
	if dry.ImportID == uuid.Nil {
		t.Fatal("a dry run without an import id answers none")
	}
	if got := hosttest.LandedStates(dry.Results); !slices.Equal(got, want) {
		t.Fatalf("dry run states = %v, want %v", got, want)
	}
	if dry.Results[0].AssigneeMembershipID != owner.MembershipID {
		t.Fatalf("dry run C1 owner = %q, want the admin %s", dry.Results[0].AssigneeMembershipID, owner.MembershipID)
	}
	// C3 shares C1's phone: it lands without it (an import never holds a row for its phone), its note naming
	// C1 by its row, on the dry run as on the commit.
	wantBlanked := func(pass string, l bulkimport.Landed) {
		t.Helper()
		want := completeness.Note{Field: "phone", Code: "phone_shared_blanked", Original: "9829012345", Ref: &completeness.NoteRef{Kind: "customers", SourceKey: "C1"}}
		if len(l.Notes) != 1 || !hosttest.SameNote(l.Notes[0], want) {
			t.Fatalf("%s: C3 notes = %+v, want %+v", pass, l.Notes, want)
		}
		if !slices.Contains(completeness.Fields(l.MissingFields), "phone") {
			t.Fatalf("%s: C3 missing %v, want phone", pass, completeness.Fields(l.MissingFields))
		}
	}
	wantBlanked("dry run", dry.Results[2])

	res := sendCustomers(t, f, token, bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{ImportID: dry.ImportID, FileName: "customers.xlsx", LastChunk: true, Rows: rows})
	if got := hosttest.LandedStates(res.Results); !slices.Equal(got, want) {
		t.Fatalf("commit states = %v, want %v", got, want)
	}
	wantBlanked("commit", res.Results[2])
	for _, i := range []int{0, 1, 2} {
		if r := f.Do(t, http.MethodGet, "/api/v1/crm/leads/"+res.Results[i].ID, token, nil); r.Status != http.StatusOK {
			t.Fatalf("GET lead %s = %d: %s", res.Results[i].ID, r.Status, r.Body)
		}
	}

	var created int
	hosttest.WaitFor(t, "the chunk is on the import log", func() bool {
		r := f.Do(t, http.MethodGet, "/api/v1/imports/"+dry.ImportID.String(), token, nil)
		if r.Status != http.StatusOK {
			return false
		}
		line := hosttest.DecodeInto[struct {
			CreatedCount int    `json:"created_count"`
			Kind         string `json:"kind"`
		}](t, r.Body)
		created = line.CreatedCount
		return line.CreatedCount == 3 && line.Kind == "customers"
	})
	if created != 3 {
		t.Fatalf("log line created = %d, want 3", created)
	}

	// The chunk's hold (the keyless row) reaches the inbox through its event, asynchronously.
	hosttest.WaitFor(t, "one open inbox row of kind customers", func() bool {
		open, err := importsadapters.NewInboxRepository(f.Pool, pg.NewTransactor(f.Pool)).
			ListByFilter(t.Context(), tenancy.ID(owner.TenantID), importsinbox.Filter{Status: importsinbox.StatusOpen}, pagination.Cursor{}, 10)
		if err != nil {
			t.Fatalf("open inbox rows: %v", err)
		}
		n := 0
		for _, row := range open {
			if row.Kind() == string(bulkimport.KindCustomers) {
				n++
			}
		}
		return n == 1
	})

	// A new run lands nothing twice: each landed row is already there under the lead it created.
	rerun := sendCustomers(t, f, token, bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{ImportID: uuid.New(), FileName: "customers.xlsx", LastChunk: true, Rows: rows[:2]})
	if got := hosttest.LandedStates(rerun.Results); !slices.Equal(got, []bulkimport.State{"already_there", "already_there"}) {
		t.Fatalf("rerun states = %v", got)
	}
	for i := range 2 {
		if rerun.Results[i].ID != res.Results[i].ID {
			t.Fatalf("rerun row %d names %s, want %s", i, rerun.Results[i].ID, res.Results[i].ID)
		}
	}
}
