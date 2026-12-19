package command_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition/renditiontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type sample struct{ labels []string }

func (s sample) Meta() printdoc.Meta {
	return printdoc.Meta{Kind: "invoice", Number: "INV/1", SourceVersion: 1, CopyLabels: s.labels}
}
func (s sample) Data() printdoc.Picturer { return printdoc.Sheet{} }

type loader struct {
	doc sample
	err error
}

func (l loader) Load(context.Context, printdoc.LoadQuery) (printdoc.Document, error) {
	return l.doc, l.err
}

type pages struct{}

func (pages) Render(_ string, _ printdoc.Picturer, label string) (printdoc.Page, error) {
	return printdoc.Page{Index: []byte(label)}, nil
}

// printer "prints" a page as its label and counts its calls.
type printer struct {
	err               error
	converted, merged int
}

func (p *printer) Convert(_ context.Context, page printdoc.Page) ([]byte, error) {
	if p.err != nil {
		return nil, p.err
	}
	p.converted++
	return []byte("/Type /Page " + string(page.Index)), nil
}

func (p *printer) Merge(_ context.Context, pdfs [][]byte) ([]byte, error) {
	p.merged++
	return bytes.Join(pdfs, []byte("+")), nil
}

type objects map[string][]byte

func (o objects) Put(_ context.Context, key string, body []byte, _ string) error {
	o[key] = body
	return nil
}

func (o objects) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	return io.NopCloser(strings.NewReader(string(o[key]))), int64(len(o[key])), nil
}

type labels []string

func (l labels) CopyLabels(context.Context, tenant.ID, kind.Slug) ([]string, error) { return l, nil }

type rig struct {
	repo    *renditiontest.FakeRepository
	printer *printer
	store   objects
	handler command.RenderDocumentHandler
}

func newRig(l loader, configured printdoc.LabelReader, configurable bool) rig {
	r := rig{repo: renditiontest.NewFakeRepository(), printer: &printer{}, store: objects{}}
	if configured == nil {
		configured = labels{}
	}
	r.handler = command.NewRenderDocumentHandler(command.RenderDocumentDeps{
		Kinds:      kind.Registry{kind.Invoice: {Slug: kind.Invoice, Template: "t", TemplateVersion: 1, LabelsConfigurable: configurable}},
		Loaders:    printdoc.Loaders{kind.Invoice: l},
		Labels:     configured,
		Pages:      pages{},
		Renderer:   r.printer,
		Store:      r.store,
		Renditions: r.repo,
		Now:        time.Now,
		NewID:      func() rendition.ID { return rendition.ID(uuid.NewString()) },
		Meter:      noop.NewMeterProvider().Meter("test"),
	})
	return r
}

func (r rig) render(t *testing.T, variant rendition.Variant) (string, command.RenderResult, error) {
	t.Helper()
	res, err := r.handler.Handle(t.Context(), command.RenderDocumentCommand{
		TenantID: "t1", Kind: kind.Invoice, SourceID: "s1", Variant: variant, Trigger: rendition.TriggerRequested,
	})
	if err != nil {
		return "", res, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return string(body), res, nil
}

var three = []string{"Original", "Duplicate", "Triplicate"}

func TestRender_ThreeLabelsConvertThreeMergeOnce(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: three}}, nil, false)

	body, res, err := r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	assert.Equal(t, "/Type /Page Original+/Type /Page Duplicate+/Type /Page Triplicate", body)
	assert.Equal(t, 3, res.Rendition.Pages())
	assert.Equal(t, 3, r.printer.converted)
	assert.Equal(t, 1, r.printer.merged)
	assert.Len(t, r.repo.ByKey, 2)

	share, _, err := r.render(t, rendition.VariantShare)
	require.NoError(t, err)
	assert.Equal(t, "/Type /Page Original", share)
	assert.Equal(t, 3, r.printer.converted, "the share copy came from the same pass")
}

func TestRender_ArchivedServesWithoutRendering(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{}}, nil, false)
	first, _, err := r.render(t, rendition.VariantShare)
	require.NoError(t, err)

	second, _, err := r.render(t, rendition.VariantShare)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Equal(t, 1, r.printer.converted)
}

func TestRender_OneLabelIsOneFileForBoth(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: []string{"Original"}}}, nil, false)

	_, res, err := r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	assert.Equal(t, rendition.VariantShare, res.Rendition.Key().Variant)
	_, _, err = r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	assert.Equal(t, 1, r.printer.converted)
	assert.Equal(t, 0, r.printer.merged)
	assert.Len(t, r.repo.ByKey, 1)
}

func TestRender_CompanyLabelsReplaceTheDefaults(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: three}}, labels{"Buyer", "Seller"}, true)

	body, _, err := r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	assert.Equal(t, "/Type /Page Buyer+/Type /Page Seller", body)
}

func TestRender_RendererDownServesTheArchive(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: three}}, nil, false)
	_, _, err := r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	r.printer.err = printdoc.ErrRendererUnavailable

	_, _, err = r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
}

func TestRender_RendererDownArchivesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: three}}, nil, false)
	r.printer.err = printdoc.ErrRendererUnavailable

	_, _, err := r.render(t, rendition.VariantPrint)
	require.ErrorIs(t, err, printdoc.ErrRendererUnavailable)
	assert.Empty(t, r.store)
	assert.Empty(t, r.repo.ByKey)
}

func TestRender_UnreachableDocumentRendersNothing(t *testing.T) {
	t.Parallel()
	r := newRig(loader{err: printdoc.ErrSourceNotFound}, nil, false)

	_, _, err := r.render(t, rendition.VariantShare)
	require.ErrorIs(t, err, printdoc.ErrSourceNotFound)
	assert.Zero(t, r.printer.converted)
}
