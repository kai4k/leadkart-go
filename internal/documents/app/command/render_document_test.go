package command_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition/renditiontest"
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

// pages "lays out" a document as its copy labels and counts the copies laid out.
type pages struct {
	err    error
	passes int
}

func (p *pages) Render(_ string, _ printdoc.Picturer, labels []string) ([]byte, error) {
	if p.err != nil {
		return nil, p.err
	}
	p.passes++
	return []byte("<p>" + strings.Join(labels, "+")), nil
}

type labels []string

func (l labels) CopyLabels(context.Context, tenancy.ID, kind.Slug) ([]string, error) { return l, nil }

type rig struct {
	repo    *renditiontest.FakeRepository
	pages   *pages
	handler command.RenderDocumentHandler
}

func newRig(l loader, configured printdoc.LabelReader, configurable bool) rig {
	r := rig{repo: renditiontest.NewFakeRepository(), pages: &pages{}}
	if configured == nil {
		configured = labels{}
	}
	r.handler = command.NewRenderDocumentHandler(command.RenderDocumentDeps{
		Kinds:      kind.Registry{kind.Invoice: {Slug: kind.Invoice, Template: "t", TemplateVersion: 1, LabelsConfigurable: configurable}},
		Loaders:    printdoc.Loaders{kind.Invoice: l},
		Labels:     configured,
		Pages:      r.pages,
		Files:      filetest.NewFakeRepository(),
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
	return string(res.HTML), res, err
}

var three = []string{"Original", "Duplicate", "Triplicate"}

func TestRender_ThreeLabelsArchiveThePrintAndShareCopies(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: three}}, nil, false)

	body, _, err := r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	assert.Equal(t, "<p>Original+Duplicate+Triplicate", body)
	assert.Len(t, r.repo.ByKey, 2)

	share, _, err := r.render(t, rendition.VariantShare)
	require.NoError(t, err)
	assert.Equal(t, "<p>Original", share)
	assert.Equal(t, 2, r.pages.passes, "the share copy came from the same pass")
}

func TestRender_ArchivedServesWithoutRendering(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: []string{"Original"}}}, nil, false)
	first, _, err := r.render(t, rendition.VariantShare)
	require.NoError(t, err)

	second, res, err := r.render(t, rendition.VariantShare)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.False(t, res.Rendered)
	assert.Equal(t, 1, r.pages.passes)
}

func TestRender_OneLabelIsOneFileForBoth(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: []string{"Original"}}}, nil, false)

	_, res, err := r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	assert.Equal(t, rendition.VariantShare, res.Rendition.Key().Variant)
	_, _, err = r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	assert.Equal(t, 1, r.pages.passes)
	assert.Len(t, r.repo.ByKey, 1)
}

func TestRender_CompanyLabelsReplaceTheDefaults(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: three}}, labels{"Buyer", "Seller"}, true)

	body, _, err := r.render(t, rendition.VariantPrint)
	require.NoError(t, err)
	assert.Equal(t, "<p>Buyer+Seller", body)
}

func TestRender_ALayoutFaultArchivesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(loader{doc: sample{labels: three}}, nil, false)
	r.pages.err = errors.New("bad template")

	_, _, err := r.render(t, rendition.VariantPrint)
	require.ErrorIs(t, err, r.pages.err)
	assert.Empty(t, r.repo.ByKey)
}

func TestRender_UnreachableDocumentRendersNothing(t *testing.T) {
	t.Parallel()
	r := newRig(loader{err: printdoc.ErrSourceNotFound}, nil, false)

	_, _, err := r.render(t, rendition.VariantShare)
	require.ErrorIs(t, err, printdoc.ErrSourceNotFound)
	assert.Zero(t, r.pages.passes)
}
