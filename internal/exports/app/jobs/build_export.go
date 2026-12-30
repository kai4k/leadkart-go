// Package jobs holds the exports module's River workers (ADR 0094): the build of one export and the
// daily purge of old requests.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

const (
	// QueueBuild is the queue builds wait on; the worker host runs BuildWorkers of them at once.
	QueueBuild = "exports_build" // the literal in InsertOpts is what the queue-name gate reads
	// BuildWorkers is how many exports one worker process builds at once.
	BuildWorkers = 4

	buildTimeout  = 10 * time.Minute
	buildAttempts = 3
	// giveUpTimeout bounds marking a request failed, which also runs when the job's own time is up.
	giveUpTimeout = 30 * time.Second
)

// BuildJob builds the file of one export request.
//
// river:idempotent — only a pending request is built, and MarkReady refuses a second finish.
type BuildJob struct {
	TenantID  string `json:"tenant_id"`
	RequestID string `json:"request_id"`
}

// Kind returns the river-stable job kind. Never rename.
func (BuildJob) Kind() string { return "exports.build" }

// InsertOpts puts the job on its queue, once per request.
func (BuildJob) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: "exports_build", MaxAttempts: buildAttempts, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// BuildEnqueuer queues one build, once per export.
type BuildEnqueuer interface {
	EnqueueBuild(ctx context.Context, tenantID, exportID uuid.UUID) error
}

// FilePutter stores a built file.
type FilePutter interface {
	PutFile(ctx context.Context, key, path, contentType string) error
}

// BuildWorker runs [BuildJob].
//
// shortcut: a request whose worker process dies (or whose builder panics) on the last attempt stays
// pending until the purge deletes it; add a sweep if members hit the pending cap because of it.
type BuildWorker struct {
	river.WorkerDefaults[BuildJob]
	requests exportrequest.Repository
	files    FilePutter
	builders map[string]app.Builder
	now      func() time.Time
	log      *slog.Logger
}

// NewBuildWorker wires the worker.
func NewBuildWorker(requests exportrequest.Repository, files FilePutter, builders []app.Builder, now func() time.Time, log *slog.Logger) *BuildWorker {
	if requests == nil || files == nil || now == nil || log == nil {
		panic("jobs: NewBuildWorker requests, files, now and log required")
	}
	byRoute := make(map[string]app.Builder, len(builders))
	for _, b := range builders {
		byRoute[b.Route] = b
	}
	return &BuildWorker{requests: requests, files: files, builders: byRoute, now: now, log: log}
}

// Timeout bounds one build.
func (*BuildWorker) Timeout(*river.Job[BuildJob]) time.Duration { return buildTimeout }

// Work builds the file as the requester and announces it; the last failed attempt marks the request failed.
func (w *BuildWorker) Work(ctx context.Context, job *river.Job[BuildJob]) error {
	tenantID := tenancy.ID(job.Args.TenantID)
	id := exportrequest.ID(job.Args.RequestID)
	ctx = tenancy.WithID(ctx, tenantID)
	e, err := w.requests.GetByID(ctx, tenantID, id)
	if errors.Is(err, exportrequest.ErrNotFound) {
		return nil
	}
	if err == nil {
		if e.Status() != exportrequest.StatusPending {
			return nil
		}
		err = w.build(ctx, e)
	}
	if err == nil || errors.Is(err, exportrequest.ErrNotPending) {
		return nil
	}
	if job.Attempt >= job.MaxAttempts {
		w.giveUp(ctx, tenantID, id, err)
	}
	return fmt.Errorf("build export %s: %w", id, err)
}

func (w *BuildWorker) build(ctx context.Context, e *exportrequest.ExportRequest) error {
	spec := e.Spec()
	builder, ok := w.builders[spec.Route]
	if !ok {
		return fmt.Errorf("no builder for %q", spec.Route)
	}
	var claims tokenclaims.Claims
	if err := json.Unmarshal(e.Claims(), &claims); err != nil {
		return fmt.Errorf("stored claims: %w", err)
	}
	q, err := url.ParseQuery(spec.Query)
	if err != nil {
		return fmt.Errorf("stored query: %w", err)
	}
	file, err := os.CreateTemp("", "export-*")
	if err != nil {
		return fmt.Errorf("temp file: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }()
	built, err := builder.Build(authn.ActingAs(ctx, &claims), spec.Format, q, file)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write: %w", err)
	}
	key := "t/" + e.TenantID().String() + "/exports/" + e.ID().String()
	if err := w.files.PutFile(ctx, key, file.Name(), built.ContentType); err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	return w.requests.UpdateByID(ctx, e.TenantID(), e.ID(), func(e *exportrequest.ExportRequest) error {
		return e.MarkReady(built.FileName, key, built.Rows, w.now())
	})
}

func (w *BuildWorker) giveUp(ctx context.Context, tenantID tenancy.ID, id exportrequest.ID, cause error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), giveUpTimeout)
	defer cancel()
	err := w.requests.UpdateByID(ctx, tenantID, id, func(e *exportrequest.ExportRequest) error {
		return e.MarkFailed(w.now())
	})
	w.log.ErrorContext(ctx, "exports: build given up", "export_id", id.String(), "err", cause, "mark_err", err)
}
