//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): none of its own. This is the module's component test:
// the exports built by this package, driven through its command, event handler, build job and HTTP
// routes. The rules are proven in domain/, app/ and ports/; the SQL in adapters/.
//
// arch-test:no-timeout-needed — in-process handlers over a local database.
// arch-test:no-synctest — real Postgres.

package service_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/exports/app/command"
	"github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/exports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/exports/ports"
	"github.com/leadkart/leadkart-go/internal/exports/service"
)

// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		_, _ = os.Stderr.WriteString("goleak: " + err.Error() + "\n")
		code = 1
	}
	os.Exit(code)
}

type signedIn struct{ c *tokenclaims.Claims }

func (s signedIn) Verify(string) (*tokenclaims.Claims, error) { return s.c, nil }

func (signedIn) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// bucket is the object store the worker writes and the API reads.
type bucket map[string]string

func (b bucket) PutFile(_ context.Context, key, path, _ string) error {
	body, err := os.ReadFile(path) //nolint:gosec // the job's own temp file
	b[key] = string(body)
	return err
}

func (b bucket) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	return io.NopCloser(strings.NewReader(b[key])), int64(len(b[key])), nil
}

// queued stands in for river: it keeps what the subscriber asks to build.
type queued []jobs.BuildJob

func (q *queued) EnqueueBuild(_ context.Context, tenantID, exportID uuid.UUID) error {
	*q = append(*q, jobs.BuildJob{TenantID: tenantID.String(), RequestID: exportID.String()})
	return nil
}

func TestExports_AnAskedFileIsBuiltAndDownloaded(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	log := slog.New(slog.DiscardHandler)
	claims := &tokenclaims.Claims{TenantID: uuid.NewString(), MembershipID: uuid.NewString(), SecurityStamp: "stamp", FamilyID: "family"}
	claims.Subject = uuid.NewString()
	tenant := tenancy.ID(claims.TenantID)
	const route = "POST /api/v1/things/export"
	builders := []app.Builder{{Route: route, Build: func(_ context.Context, _ string, _ url.Values, w io.Writer) (app.Built, error) {
		_, err := io.WriteString(w, "a,b\n1,2\n")
		return app.Built{FileName: "things.csv", ContentType: "text/csv", Rows: 1}, err
	}}}
	store, builds := bucket{}, &queued{}
	a := service.NewApplication(tx, store, builders, time.Now)
	worker := service.NewWorker(tx, store, builds, builders, time.Now, log)
	mux := http.NewServeMux()
	ports.AddRoutes(mux, log, a, signedIn{claims}, signedIn{claims})
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/exports/"+path, nil)
		req.Header.Set("Authorization", "Bearer t")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	raw, err := json.Marshal(claims)
	require.NoError(t, err)

	id, err := a.Commands.RequestExport.Handle(t.Context(), command.RequestExportCommand{
		TenantID: tenant, MembershipID: claims.MembershipID, Claims: raw,
		Spec: exportrequest.Spec{Route: route, Name: "things", Format: "csv"},
	})
	require.NoError(t, err)
	announced := messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, pool), integrationevents.Topic)
	require.Len(t, announced, 1)
	event := worker.Handlers[0].NewEvent()
	require.NoError(t, json.Unmarshal(announced[0].Message.Payload, event))
	require.NoError(t, worker.Handlers[0].Handle(tenancy.WithID(t.Context(), tenant), event))
	require.Len(t, *builds, 1)
	require.NoError(t, worker.Build.Work(t.Context(), &river.Job[jobs.BuildJob]{
		JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 3}, Args: (*builds)[0],
	}))

	status := get(id.String())
	require.Equal(t, http.StatusOK, status.Code, status.Body)
	require.Contains(t, status.Body.String(), `"ready"`)
	file := get(id.String() + "/file")
	require.Equal(t, http.StatusOK, file.Code, file.Body)
	require.Equal(t, "a,b\n1,2\n", file.Body.String())
	require.NotEmpty(t, file.Header().Get("Content-Disposition"))
}
