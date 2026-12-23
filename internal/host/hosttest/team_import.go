//go:build integration

package hosttest

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importsinbox "github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	importssubscribers "github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
)

// bulkClient is one caller's view of the bulk route: a token, the headers every call carries and
// the roles the rows name.
type BulkClient struct {
	F       HTTPFixture
	Token   string
	Headers map[string]string
	RoleID  string
	// leadRoleID is a role whose holders may manage others (a row named by manager_email needs it).
	LeadRoleID string
}

func (c BulkClient) Send(t *testing.T, importID uuid.UUID, dryRun bool, commandID string, rows ...command.ImportMemberRow) HttpResp {
	t.Helper()
	h := map[string]string{"X-Command-Id": commandID}
	for k, v := range c.Headers {
		h[k] = v
	}
	return c.F.DoWithHeaders(t, http.MethodPost, "/api/v1/users/bulk", c.Token, bulkimport.Request[command.ImportMemberRow]{
		DryRun: dryRun, ImportID: importID, FileName: "team.xlsx", LastChunk: true, Rows: rows,
	}, h)
}

func (c BulkClient) Dry(t *testing.T, importID uuid.UUID, rows ...command.ImportMemberRow) HttpResp {
	t.Helper()
	return c.Send(t, importID, true, uuid.NewString(), rows...)
}

func (c BulkClient) Commit(t *testing.T, importID uuid.UUID, rows ...command.ImportMemberRow) HttpResp {
	t.Helper()
	return c.Send(t, importID, false, uuid.NewString(), rows...)
}

func (c BulkClient) Row(addr string) command.ImportMemberRow {
	return command.ImportMemberRow{FirstName: "Imported", LastName: "Member", Email: addr, RoleIDs: []string{c.RoleID}}
}

// listed is GET /users with the query, as the owner (or the client's headers) reads it.
func (c BulkClient) Listed(t *testing.T, query string) ports.ListUsersResponse {
	t.Helper()
	r := c.F.DoWithHeaders(t, http.MethodGet, "/api/v1/users?"+query, c.Token, nil, c.Headers)
	c.F.WantStatus(t, "GET /users?"+query, r, http.StatusOK)
	return DecodeInto[ports.ListUsersResponse](t, r.Body)
}

func WantResults(t *testing.T, r HttpResp, n int) []bulkimport.RowResult {
	t.Helper()
	out := DecodeInto[struct {
		Results []bulkimport.RowResult `json:"results"`
	}](t, r.Body)
	if len(out.Results) != n {
		t.Fatalf("results = %d, want %d: %s", len(out.Results), n, r.Body)
	}
	return out.Results
}

// runImportLog starts the forwarder and a router hosting the import log's subscribers (every kind's:
// the team import, suppliers, the catalogue, customers and open bills), bound as cmd/worker binds
// them, and answers the log's repository for reading the lines. `also` are further subscribers for the same
// router (one forwarder drains the outbox, so a test that needs others passes them here).
func RunImportLog(t *testing.T, f HTTPFixture, also ...cqrs.EventHandler) *importsadapters.ImportLogRepository {
	t.Helper()
	return runImportLogOver(t, f, nil, nil, also...)
}

// runImportLogOver is runImportLog with the inbox the log's apply writes wrapped by wrapInbox (nil: as it
// is), so a test can fail the apply where a crash would; and the log's own writes (the apply, the chunk
// ledger, the log) on applyPool (nil: f.Pool) while the router and the forwarder keep f.Pool.
func runImportLogOver(t *testing.T, f HTTPFixture, wrapInbox func(importsinbox.Repository) importsinbox.Repository, applyPool *pgxpool.Pool, also ...cqrs.EventHandler) *importsadapters.ImportLogRepository {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	ap, atx := f.Pool, tx
	if applyPool != nil {
		ap, atx = applyPool, pg.NewTransactor(applyPool)
	}
	log := SilentLogger()
	repo := importsadapters.NewImportLogRepository(ap, atx)
	var rows importsinbox.Repository = importsadapters.NewInboxRepository(ap, atx)
	if wrapInbox != nil {
		rows = wrapInbox(rows)
	}
	apply := importscommand.NewApplyChunkHandler(repo.Chunks(), importsadapters.NewClaimedKeys(ap, atx), rows,
		importsadapters.NewOutboxEnqueuer(), time.Now, log)
	ingest := importssubscribers.NewChunkIngest(atx, apply, importscommand.NewRecordChunkHandler(repo.Chunks(), repo))
	sub := importssubscribers.NewIdentityChunksSubscriber(ingest)
	suppliers := importssubscribers.NewPurchaseChunksSubscriber(ingest)
	catalog := importssubscribers.NewInventoryChunksSubscriber(ingest)
	customers := importssubscribers.NewOrdersChunksSubscriber(ingest)
	crm := importssubscribers.NewCRMChunksSubscriber(ingest)
	stack := PolicyStack{Pool: f.Pool, Tx: tx, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.Pubsub.Close() })
	stack.RunRouter(t, slices.Concat(importssubscribers.Handlers(sub), importssubscribers.PurchaseHandlers(suppliers),
		importssubscribers.InventoryHandlers(catalog), importssubscribers.OrdersHandlers(customers), importssubscribers.CRMHandlers(crm), also))
	forwarder, err := messaging.NewOutboxForwarder(f.Pool, stack.Pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { _ = forwarder.Close() })
	return repo
}
