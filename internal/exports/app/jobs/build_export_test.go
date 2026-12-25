package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest/exportrequesttest"
)

const route = "POST /api/v1/things/export"

var at = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// repo records the events each update raised, which the fake drops.
type repo struct {
	*exportrequesttest.FakeRepository
	events []exportrequest.Event
}

func (r *repo) UpdateByID(ctx context.Context, tenantID tenancy.ID, id exportrequest.ID, fn func(*exportrequest.ExportRequest) error) error {
	return r.FakeRepository.UpdateByID(ctx, tenantID, id, func(e *exportrequest.ExportRequest) error {
		err := fn(e)
		r.events = append(r.events, e.PullEvents()...)
		return err
	})
}

type putter func(key string) error

func (p putter) PutFile(_ context.Context, tenantID tenancy.ID, id exportrequest.ID, _ string) error {
	return p(tenantID.String() + "/" + id.String())
}

// run builds one stored request on the given attempt of 3.
func run(t *testing.T, attempt int, files putter, build func(context.Context, url.Values, io.Writer) error) (*repo, *exportrequest.ExportRequest, error) {
	t.Helper()
	claims, err := json.Marshal(tokenclaims.Claims{TenantID: "t1", MembershipID: "m1"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	e, err := exportrequest.New("e1", "t1", "m1", exportrequest.Spec{Route: route, Name: "things", Format: "csv", Query: "a=1"}, claims, at)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r := &repo{FakeRepository: exportrequesttest.NewFakeRepository()}
	if _, err := r.Add(t.Context(), e); err != nil {
		t.Fatalf("Add: %v", err)
	}
	w := jobs.NewBuildWorker(r, files, []app.Builder{{Route: route, Build: func(ctx context.Context, _ string, q url.Values, out io.Writer) (app.Built, error) {
		return app.Built{FileName: "things.csv", ContentType: "text/csv", Rows: 1}, build(ctx, q, out)
	}}}, func() time.Time { return at }, slog.New(slog.DiscardHandler))
	workErr := w.Work(t.Context(), &river.Job[jobs.BuildJob]{
		JobRow: &rivertype.JobRow{Attempt: attempt, MaxAttempts: 3},
		Args:   jobs.BuildJob{TenantID: "t1", RequestID: "e1"},
	})
	got, err := r.GetByID(t.Context(), "t1", "e1")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return r, got, workErr
}

func ok(context.Context, url.Values, io.Writer) error { return nil }

func TestBuildExport_ReadyOnlyAfterTheWholeFileIsStored(t *testing.T) {
	t.Parallel()
	r, got, err := run(t, 1, func(string) error { return errors.New("database down") }, ok)
	if err == nil || got.Status() != exportrequest.StatusPending || len(r.events) != 0 {
		t.Fatalf("failed store: err = %v, status = %s, events = %v; want an error and a pending request", err, got.Status(), r.events)
	}

	r, got, err = run(t, 1, func(string) error { return nil }, ok)
	if err != nil || got.Status() != exportrequest.StatusReady || len(r.events) != 1 {
		t.Fatalf("err = %v, status = %s, events = %v", err, got.Status(), r.events)
	}
}

func TestBuildExport_LastAttemptFailureMarksFailedAndPublishes(t *testing.T) {
	t.Parallel()
	r, got, err := run(t, 3, func(string) error { return nil }, func(context.Context, url.Values, io.Writer) error { return errors.New("boom") })

	if err == nil || got.Status() != exportrequest.StatusFailed || len(r.events) != 1 {
		t.Fatalf("err = %v, status = %s, events = %v", err, got.Status(), r.events)
	}
	if _, isFailed := r.events[0].(exportrequest.FailedEvent); !isFailed {
		t.Fatalf("event = %T, want FailedEvent", r.events[0])
	}
}

func TestBuildExport_AppliesTheRequestersRowScope(t *testing.T) {
	t.Parallel()
	_, _, err := run(t, 1, func(string) error { return nil }, func(ctx context.Context, q url.Values, _ io.Writer) error {
		claims, found := authn.ClaimsFromContext(ctx)
		tenantID, _ := tenancy.FromContext(ctx)
		if !found || claims.MembershipID != "m1" || tenantID != "t1" || q.Get("a") != "1" {
			t.Errorf("builder saw claims %+v, tenant %q, query %v", claims, tenantID, q)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Work: %v", err)
	}
}
