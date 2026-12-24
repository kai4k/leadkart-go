//go:build integration

// SQL-CONTRACT COVERAGE for this file: none — the renderer and the object store speak HTTP.
//
// arch-test:no-timeout-needed — the adapters bound every call themselves.
//
// arch-test:no-synctest — real containers on the real clock.

package adapters_test

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/objectstore/objectstoretest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/adapters/render"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition/renditiontest"
)

// orderPaper is one purchase order on its way to the archive.
type orderPaper struct{ data *sources.PurchaseOrderData }

func (o orderPaper) Load(context.Context, printdoc.LoadQuery) (printdoc.Document, error) {
	return o, nil
}

func (o orderPaper) Meta() printdoc.Meta {
	return printdoc.Meta{Kind: kind.PurchaseOrder, Number: "PO/1", SourceVersion: 1}
}

func (o orderPaper) Data() printdoc.Picturer { return o.data }

type noCopyLabels struct{}

func (noCopyLabels) CopyLabels(context.Context, tenancy.ID, kind.Slug) ([]string, error) {
	return nil, nil
}

// The shipped template is printed by the real renderer and kept by the real store under Object Lock.
func TestRenderDocument_ArchivesTheRealPDFUnderObjectLock(t *testing.T) {
	t.Parallel()
	renderer := startGotenberg(t)
	s := objectstoretest.Start(t)
	store := s.Bucket(t, "archive", minio.Compliance, 8)
	kit, err := render.New()
	require.NoError(t, err)
	handler := command.NewRenderDocumentHandler(command.RenderDocumentDeps{
		Kinds:   kind.Registered(),
		Loaders: printdoc.Loaders{kind.PurchaseOrder: orderPaper{&sources.PurchaseOrderData{}}},
		Labels:  noCopyLabels{}, Pages: kit, Renderer: renderer, Store: store,
		Renditions: renditiontest.NewFakeRepository(), Now: time.Now,
		NewID: func() rendition.ID { return rendition.ID(uuid.NewString()) },
		Meter: noop.NewMeterProvider().Meter("test"),
	})
	cmd := command.RenderDocumentCommand{
		TenantID: tenancy.ID(uuid.NewString()), Kind: kind.PurchaseOrder, SourceID: uuid.NewString(),
		Variant: rendition.VariantShare, Trigger: rendition.TriggerRequested,
		By: rendition.Author{MembershipID: memberid.ID(uuid.NewString())},
	}
	read := func() (command.RenderResult, []byte) {
		res, err := handler.Handle(s.Ctx, cmd)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return res, body
	}

	first, pdf := read()
	assert.True(t, first.Rendered)
	require.True(t, bytes.HasPrefix(pdf, []byte("%PDF-")))
	again, kept := read()
	assert.False(t, again.Rendered)
	assert.Equal(t, pdf, kept, "the archived file is served as it was printed")

	key := first.Rendition.ObjectKey()
	require.ErrorIs(t, store.Put(s.Ctx, key, []byte("other"), "application/pdf"), app.ErrObjectExists)
	stat, err := s.Admin.StatObject(s.Ctx, "archive", key, minio.StatObjectOptions{})
	require.NoError(t, err)
	mode, until, err := s.Admin.GetObjectRetention(s.Ctx, "archive", key, stat.VersionID)
	require.NoError(t, err)
	require.NotNil(t, mode)
	assert.Equal(t, minio.Compliance, *mode)
	assert.True(t, until.After(time.Now().AddDate(7, 11, 0)), "kept until %s", until)
	assert.Error(t, s.Admin.RemoveObject(s.Ctx, "archive", key, minio.RemoveObjectOptions{VersionID: stat.VersionID}),
		"the kept version cannot be deleted")
}
