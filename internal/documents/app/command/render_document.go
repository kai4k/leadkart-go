package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
)

// pageKit lays a document out as the page a browser prints, one copy for each label.
type pageKit interface {
	Render(name string, data printdoc.Picturer, labels []string) ([]byte, error)
}

// RenderDocumentCommand asks for the archived page of one business document, laying it out first
// when none is archived.
type RenderDocumentCommand struct {
	TenantID tenancy.ID
	Kind     kind.Slug
	SourceID string
	Variant  rendition.Variant
	Params   printdoc.Params
	// Scope is how far into the company's leads the caller sees.
	Scope   leadscope.Scope
	By      rendition.Author
	Trigger rendition.Trigger
}

// RenderResult is the page to serve.
type RenderResult struct {
	Rendition *rendition.Rendition
	// HTML is the archived page with its pictures in it.
	HTML []byte
	// Rendered is false when the archive already had it.
	Rendered bool
}

// RenderDocumentDeps wires the handler.
type RenderDocumentDeps struct {
	Kinds      kind.Registry
	Loaders    printdoc.Loaders
	Labels     printdoc.LabelReader
	Pages      pageKit
	Files      printdoc.ContentGetter
	Renditions rendition.Repository
	Now        func() time.Time
	NewID      func() rendition.ID
	Meter      metric.Meter
}

// RenderDocumentHandler lays a document out once and serves that page ever after, so it reprints as
// it was first made.
type RenderDocumentHandler struct {
	deps     RenderDocumentDeps
	duration metric.Float64Histogram
	failures metric.Int64Counter
}

// NewRenderDocumentHandler wires the handler.
func NewRenderDocumentHandler(d RenderDocumentDeps) RenderDocumentHandler {
	if d.Kinds == nil || d.Loaders == nil || d.Labels == nil || d.Pages == nil || d.Files == nil || d.Renditions == nil || d.Now == nil || d.NewID == nil || d.Meter == nil {
		panic("command: NewRenderDocumentHandler needs every dependency")
	}
	duration, err := d.Meter.Float64Histogram("documents.render.duration_ms")
	if err != nil {
		panic(fmt.Sprintf("command: render duration instrument: %v", err))
	}
	failures, err := d.Meter.Int64Counter("documents.render.failures")
	if err != nil {
		panic(fmt.Sprintf("command: render failures instrument: %v", err))
	}
	return RenderDocumentHandler{deps: d, duration: duration, failures: failures}
}

// Handle answers the page: kind.ErrUnknown, printdoc.ErrSourceNotFound and printdoc.ErrSourceNotReady
// refuse it.
func (h RenderDocumentHandler) Handle(ctx context.Context, cmd RenderDocumentCommand) (RenderResult, error) {
	start := h.deps.Now()
	res, err := h.serve(ctx, cmd)
	h.observe(ctx, cmd.Kind, start, res.Rendered, err)
	if err != nil {
		return RenderResult{}, fmt.Errorf("render document: %w", err)
	}
	return res, nil
}

// printJob is one loaded document on its way to the archive.
type printJob struct {
	cmd   RenderDocumentCommand
	entry kind.Entry
	doc   printdoc.Document
	key   rendition.Key
}

func (h RenderDocumentHandler) serve(ctx context.Context, cmd RenderDocumentCommand) (RenderResult, error) {
	job, err := h.load(ctx, cmd)
	if err != nil {
		return RenderResult{}, err
	}
	if res, found, err := h.archived(ctx, cmd.TenantID, job.key); err != nil || found {
		return res, err
	}
	labels, err := h.labels(ctx, job)
	if err != nil {
		return RenderResult{}, err
	}
	if len(labels) <= 1 && job.key.Variant == rendition.VariantPrint {
		// One copy is one file, archived as the share copy.
		job.key.Variant = rendition.VariantShare
		if res, found, err := h.archived(ctx, cmd.TenantID, job.key); err != nil || found {
			return res, err
		}
	}
	return h.print(ctx, job, labels)
}

func (h RenderDocumentHandler) load(ctx context.Context, cmd RenderDocumentCommand) (printJob, error) {
	entry, err := h.deps.Kinds.Entry(string(cmd.Kind))
	if err != nil {
		return printJob{}, err
	}
	loader, ok := h.deps.Loaders[entry.Slug]
	if !ok {
		return printJob{}, fmt.Errorf("%w: %s has no loader", kind.ErrUnknown, string(entry.Slug))
	}
	doc, err := loader.Load(ctx, printdoc.LoadQuery{
		TenantID: cmd.TenantID, SourceID: cmd.SourceID, Scope: cmd.Scope, Params: cmd.Params,
	})
	if err != nil {
		return printJob{}, fmt.Errorf("load %s: %w", entry.Slug, err)
	}
	meta := doc.Meta()
	return printJob{cmd: cmd, entry: entry, doc: doc, key: rendition.Key{
		Kind: entry.Slug, SourceID: cmd.SourceID, SourceVersion: meta.SourceVersion,
		Variant: cmd.Variant, ParamsKey: meta.ParamsKey,
	}}, nil
}

func (h RenderDocumentHandler) labels(ctx context.Context, job printJob) ([]string, error) {
	if !job.entry.LabelsConfigurable {
		return job.doc.Meta().CopyLabels, nil
	}
	labels, err := h.deps.Labels.CopyLabels(ctx, job.cmd.TenantID, job.entry.Slug)
	if err != nil {
		return nil, fmt.Errorf("copy labels: %w", err)
	}
	return labels, nil
}

func (h RenderDocumentHandler) archived(ctx context.Context, tenantID tenancy.ID, key rendition.Key) (RenderResult, bool, error) {
	r, err := h.deps.Renditions.GetByKey(ctx, tenantID, key)
	if errors.Is(err, rendition.ErrNotFound) {
		return RenderResult{}, false, nil
	}
	if err != nil {
		return RenderResult{}, false, fmt.Errorf("find rendition: %w", err)
	}
	res, err := h.result(ctx, r, false)
	return res, true, err
}

func (h RenderDocumentHandler) result(ctx context.Context, r *rendition.Rendition, rendered bool) (RenderResult, error) {
	page, err := printdoc.Inline(ctx, h.deps.Files, r.TenantID(), r.Content())
	if err != nil {
		return RenderResult{}, err
	}
	return RenderResult{Rendition: r, HTML: page, Rendered: rendered}, nil
}

// print lays out both variants at once, the share page (first copy) and the print page (all copies),
// so they say the same.
func (h RenderDocumentHandler) print(ctx context.Context, job printJob, labels []string) (RenderResult, error) {
	share, err := h.archive(ctx, job, rendition.VariantShare, labels[:min(1, len(labels))])
	if err != nil || len(labels) <= 1 {
		return share, err
	}
	printed, err := h.archive(ctx, job, rendition.VariantPrint, labels)
	if err != nil || job.key.Variant == rendition.VariantPrint {
		return printed, err
	}
	return share, nil
}

// archive lays the copies out and records them; when another request recorded the key first, its page
// is the answer.
func (h RenderDocumentHandler) archive(ctx context.Context, job printJob, variant rendition.Variant, labels []string) (RenderResult, error) {
	key := job.key
	key.Variant = variant
	page, err := h.deps.Pages.Render(job.entry.Template, job.doc.Data(), labels)
	if err != nil {
		return RenderResult{}, fmt.Errorf("lay out: %w", err)
	}
	r, err := rendition.New(h.deps.NewID(), job.cmd.TenantID, key, job.doc.Meta().Number,
		job.entry.TemplateVersion, page, job.cmd.Trigger, job.cmd.By, h.deps.Now())
	if err != nil {
		return RenderResult{}, err
	}
	err = h.deps.Renditions.Add(ctx, r)
	if errors.Is(err, rendition.ErrKeyTaken) {
		res, found, ferr := h.archived(ctx, job.cmd.TenantID, key)
		if ferr != nil || found {
			return res, ferr
		}
	}
	if err != nil {
		return RenderResult{}, fmt.Errorf("record: %w", err)
	}
	return h.result(ctx, r, true)
}

func (h RenderDocumentHandler) observe(ctx context.Context, k kind.Slug, start time.Time, rendered bool, err error) {
	outcome, reason := "archived", ""
	switch {
	case errors.Is(err, printdoc.ErrSourceNotFound) || errors.Is(err, printdoc.ErrSourceNotReady) || errors.Is(err, kind.ErrUnknown):
		return
	case err != nil:
		outcome, reason = "failed", "internal"
	case rendered:
		outcome = "rendered"
	}
	of := attribute.String("kind", string(k))
	h.duration.Record(ctx, float64(h.deps.Now().Sub(start))/float64(time.Millisecond),
		metric.WithAttributes(of, attribute.String("outcome", outcome)))
	if reason != "" {
		h.failures.Add(ctx, 1, metric.WithAttributes(of, attribute.String("reason", reason)))
	}
}
