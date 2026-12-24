//go:build integration

// arch-test:no-timeout-needed — NewPurchaseRig → StartWiredPostgresForHTTP bounds the container;
// every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real routes and the real build job against a real Postgres.

// The Payables file holds what the list shows, and each ask leaves one api.export row.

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

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	exportsbuilders "github.com/leadkart/leadkart-go/internal/exports/ports/builders"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

type builtFile struct{ body []byte }

func (b *builtFile) PutFile(_ context.Context, _, path, _ string) error {
	body, err := os.ReadFile(path) //nolint:gosec // the worker's own temp file
	b.body = body
	return err
}

func TestPayablesExport_SameRowsAsTheListAndIsAudited(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	r.CreditBills(t, 40, 20)
	const route = "/api/v1/purchase/payables/export"
	const filters = "?bucket=not_due&supplier_id="

	got := r.F.AuthedJSON(t, http.MethodPost, route+filters+r.SupplierID+"&format=csv", r.Tok, nil)
	require.Equal(t, http.StatusAccepted, got.Status, string(got.Body))
	var accepted struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(got.Body, &accepted))

	tx := hosttest.DepsOf(r.F.Pool, time.Now).Tx
	log := hosttest.SilentLogger()
	builders := exportsbuilders.From(purchaseports.ExportBuilders(tablehttp.NewExporter(log, time.Now),
		bridges.NewPurchaseLists(tx, time.Now), log)...)
	file := &builtFile{}
	worker := exportsjobs.NewBuildWorker(exportsadapters.NewExportRequestRepository(tx), file, builders, time.Now, slog.New(slog.DiscardHandler))
	require.NoError(t, worker.Work(t.Context(), &river.Job[exportsjobs.BuildJob]{
		JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 1},
		Args:   exportsjobs.BuildJob{TenantID: hosttest.TenantOfToken(t, r.Tok), RequestID: accepted.ID},
	}))

	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(file.body, []byte("\ufeff")))).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	at := slices.Index(rows[0], "Supplier invoice")
	require.GreaterOrEqual(t, at, 0, "header %v", rows[0])
	var inFile []string
	for _, row := range rows[1:] {
		inFile = append(inFile, row[at])
	}
	items, _ := r.Get(t, "/payables"+filters+r.SupplierID)["items"].([]any)
	var listed []string
	for _, item := range items {
		number, _ := item.(map[string]any)["invoice_no"].(string)
		listed = append(listed, number)
	}
	require.Len(t, listed, 2)
	require.Equal(t, listed, inFile)

	audited := hosttest.WriteAuditRows(t, r.F.Pool, "POST "+route, "", "")
	require.Len(t, audited, 1)
	require.Equal(t, audit.ActionAPIExport, audited[0].Action)
	require.True(t, audited[0].Succeeded)
	require.Equal(t, "not_due", audited[0].Payload.Params["bucket"])
	require.Equal(t, r.SupplierID, audited[0].Payload.Params["supplier_id"])
}
