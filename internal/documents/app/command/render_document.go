package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const pdfType = "application/pdf"

// pageKit lays one labelled copy out as a page to print.
type pageKit interface {
	Render(name string, data printdoc.Picturer, copyLabel string) (printdoc.Page, error)
}

// pdfPrinter turns pages into PDFs and joins them.
type pdfPrinter interface {
	Convert(ctx context.Context, page printdoc.Page) ([]byte, error)
	Merge(ctx context.Context, pdfs [][]byte) ([]byte, error)
}

// objectArchive writes rendered bytes and reads them back.
type objectArchive interface {
	objectPutter
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
}

// RenderDocumentCommand asks for the archived PDF of one business document, printing it first when
// none is archived.
type RenderDocumentCommand struct {
	TenantID tenant.ID
	Kind     kind.Slug
	SourceID string
	Variant  rendition.Variant
	Params   printdoc.Params
	// Scope is how far into the company's leads the caller sees.
	Scope   leadscope.Scope
	By      rendition.Author
	Trigger rendition.Trigger
}

// RenderResult is the PDF to serve; the caller closes Body.
type RenderResult struct {
	Rendition *rendition.Rendition
	Body      io.ReadCloser
	// Rendered is false when the archive already had it.
	Rendered bool
}

// RenderDocumentDeps wires the handler.
type RenderDocumentDeps struct {
	Kinds      kind.Registry
	Loaders    printdoc.Loaders
	Labels     printdoc.LabelReader
	Pages      pageKit
	Renderer   pdfPrinter
	Store      objectArchive
	Renditions rendition.Repository
	Now        func() time.Time
	NewID      func() rendition.ID
	Meter      metric.Meter
}

// RenderDocumentHandler prints a document once and serves that file ever after. The renderer and
// the store are called outside any database transaction; each file is stored before its row, so a
// row never points at bytes that are not there.
type RenderDocumentHandler struct {
	deps     RenderDocumentDeps
	duration metric.Float64Histogram
	failures metric.Int64Counter
}

// NewRenderDocumentHandler wires the handler.
func NewRenderDocumentHandler(d RenderDocumentDeps) RenderDocumentHandler {
	if d.Kinds == nil || d.Loaders == nil || d.Labels == nil || d.Pages == nil || d.Renderer == nil ||
		d.Store == nil || d.Renditions == nil || d.Now == nil || d.NewID == nil || d.Meter == nil {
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

// Handle answers the PDF: kind.ErrUnknown, printdoc.ErrSourceNotFound, printdoc.ErrSourceNotReady
// and printdoc.ErrRendererUnavailable refuse it.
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

func (h RenderDocumentHandler) archived(ctx context.Context, tenantID tenant.ID, key rendition.Key) (RenderResult, bool, error) {
	r, err := h.deps.Renditions.GetByKey(ctx, tenantID, key)
	if errors.Is(err, rendition.ErrNotFound) {
		return RenderResult{}, false, nil
	}
	if err != nil {
		return RenderResult{}, false, fmt.Errorf("find rendition: %w", err)
	}
	body, _, err := h.deps.Store.Get(ctx, r.ObjectKey())
	if err != nil {
		return RenderResult{}, false, fmt.Errorf("open rendition: %w", err)
	}
	return RenderResult{Rendition: r, Body: body}, true, nil
}

// print renders every copy in one pass, so both variants are archived from it: the first copy as the
// share file, all of them joined as the print file.
func (h RenderDocumentHandler) print(ctx context.Context, job printJob, labels []string) (RenderResult, error) {
	if len(labels) == 0 {
		labels = []string{""}
	}
	copies := make([][]byte, 0, len(labels))
	pages := 0
	for _, label := range labels {
		page, err := h.deps.Pages.Render(job.entry.Template, job.doc.Data(), label)
		if err != nil {
			return RenderResult{}, fmt.Errorf("lay out: %w", err)
		}
		pdf, err := h.deps.Renderer.Convert(ctx, page)
		if err != nil {
			return RenderResult{}, fmt.Errorf("convert: %w", err)
		}
		copies = append(copies, pdf)
		pages += pageCount(pdf)
	}
	var joined []byte
	if len(copies) > 1 {
		var err error
		if joined, err = h.deps.Renderer.Merge(ctx, copies); err != nil {
			return RenderResult{}, fmt.Errorf("merge: %w", err)
		}
	}

	share, err := h.archive(ctx, job, rendition.VariantShare, copies[0], pageCount(copies[0]))
	if err != nil || joined == nil {
		return share, err
	}
	printed, err := h.archive(ctx, job, rendition.VariantPrint, joined, pages)
	if err != nil {
		_ = share.Body.Close()
		return RenderResult{}, err
	}
	if job.key.Variant == rendition.VariantShare {
		_ = printed.Body.Close()
		return share, nil
	}
	_ = share.Body.Close()
	return printed, nil
}

// archive stores pdf and records it; when another request recorded the key first, its file is the
// answer and pdf stays unreferenced in the store.
func (h RenderDocumentHandler) archive(ctx context.Context, job printJob, variant rendition.Variant, pdf []byte, pages int) (RenderResult, error) {
	key := job.key
	key.Variant = variant
	r, err := rendition.New(h.deps.NewID(), job.cmd.TenantID, key, job.doc.Meta().Number,
		job.entry.TemplateVersion, pdf, pages, job.cmd.Trigger, job.cmd.By, h.deps.Now())
	if err != nil {
		return RenderResult{}, err
	}
	if err := h.deps.Store.Put(ctx, r.ObjectKey(), pdf, pdfType); err != nil {
		return RenderResult{}, fmt.Errorf("store: %w", err)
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
	return RenderResult{Rendition: r, Body: io.NopCloser(bytes.NewReader(pdf)), Rendered: true}, nil
}

func (h RenderDocumentHandler) observe(ctx context.Context, k kind.Slug, start time.Time, rendered bool, err error) {
	outcome, reason := "archived", ""
	switch {
	case errors.Is(err, printdoc.ErrSourceNotFound) || errors.Is(err, printdoc.ErrSourceNotReady) || errors.Is(err, kind.ErrUnknown):
		return
	case errors.Is(err, printdoc.ErrRendererUnavailable):
		outcome, reason = "failed", "renderer_unavailable"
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

var pageObject = regexp.MustCompile(`/Type\s*/Page\b`)

// pageCount counts the page objects the renderer wrote; a file it cannot be read from counts one.
func pageCount(pdf []byte) int {
	return max(1, len(pageObject.FindAll(pdf, -1)))
}
