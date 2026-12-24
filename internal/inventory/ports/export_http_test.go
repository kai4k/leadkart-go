//go:build integration

// arch-test:no-timeout-needed — NewExportsFixture → StartWiredPostgresForHTTP bounds the container;
// every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real routes and the real build job against a real Postgres.

// The medicine and batch files hold what their lists show.

package ports_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	exportsbuilders "github.com/leadkart/leadkart-go/internal/exports/ports/builders"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
)

type builtStock struct{ body []byte }

func (b *builtStock) PutFile(_ context.Context, _, path, _ string) error {
	body, err := os.ReadFile(path) //nolint:gosec // the worker's own temp file
	b.body = body
	return err
}

// exportedStock asks for a list's CSV, runs the build job and returns the named column of its rows.
func exportedStock(t *testing.T, f hosttest.HTTPFixture, tok, list, query, column string) []string {
	t.Helper()
	got := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/"+list+"/export?format=csv"+query, tok, nil)
	require.Equal(t, http.StatusAccepted, got.Status, string(got.Body))
	var accepted struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(got.Body, &accepted))

	tx := hosttest.DepsOf(f.Pool, time.Now).Tx
	log := hosttest.SilentLogger()
	builders := exportsbuilders.From(inventoryports.ExportBuilders(tablehttp.NewExporter(log, time.Now),
		bridges.NewInventoryLists(tx, time.Now), log)...)
	file := &builtStock{}
	worker := exportsjobs.NewBuildWorker(exportsadapters.NewExportRequestRepository(tx), file, builders, time.Now, slog.New(slog.DiscardHandler))
	require.NoError(t, worker.Work(t.Context(), &river.Job[exportsjobs.BuildJob]{
		JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 1},
		Args:   exportsjobs.BuildJob{TenantID: hosttest.TenantOfToken(t, tok), RequestID: accepted.ID},
	}))

	all, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(file.body, []byte("\ufeff")))).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, all)
	at := slices.Index(all[0], column)
	require.GreaterOrEqual(t, at, 0, "header %v", all[0])
	cells := []string{}
	for _, row := range all[1:] {
		cells = append(cells, row[at])
	}
	return cells
}

func TestInventoryExports_FollowTheirLists(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewExportsFixture(t, nil)
	tok := f.RegisterAndLogin(t, "stockfile").AccessToken
	stocked := hosttest.InvCreateProduct(t, f, tok, "REG-A", nil)
	hosttest.InvCreateProduct(t, f, tok, "REG-B", nil)
	now := time.Now().UTC()
	hosttest.InvBatchWithStock(t, f, tok, stocked, "LATE-1", expiry.MonthEnd(now.Year(), now.Month()+14), "inbound", 10)
	hosttest.InvBatchWithStock(t, f, tok, stocked, "SOON-1", expiry.MonthEnd(now.Year(), now.Month()+8), "inbound", 5)

	require.Equal(t, []string{"REG-B"}, exportedStock(t, f, tok, "products", "&out_of_stock=true", "SKU"))
	require.Equal(t, []string{"SOON-1", "LATE-1"}, exportedStock(t, f, tok, "batches", "&sort=expiry:asc", "Batch number"))
	// money is written in rupees, and the owner reads what the company paid
	require.Equal(t, []string{"180.00", "180.00"}, exportedStock(t, f, tok, "batches", "", "Purchase price"))
}
