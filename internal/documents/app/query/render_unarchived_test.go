package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type letterheadStub struct{ day *time.Time }

func (s letterheadStub) Letterhead(_ context.Context, _ tenant.ID, day time.Time) (printdoc.Letterhead, error) {
	*s.day = day
	return printdoc.Letterhead{LegalName: "Acme"}, nil
}

type pagesStub struct{ got *printdoc.Sheet }

func (s pagesStub) Render(name string, data printdoc.Picturer, _ string) (printdoc.Page, error) {
	*s.got = *data.(*printdoc.Sheet)
	return printdoc.Page{Index: []byte(name), Orientation: printdoc.OrientationLandscape}, nil
}

type converterStub struct {
	got *printdoc.Page
	err error
}

func (s converterStub) Convert(_ context.Context, p printdoc.Page) ([]byte, error) {
	*s.got = p
	return []byte("%PDF"), s.err
}

func TestRenderUnarchived_StoresNothing(t *testing.T) {
	t.Parallel()
	var (
		day   time.Time
		sheet printdoc.Sheet
		page  printdoc.Page
	)
	today := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	q := query.RenderUnarchivedQuery{TenantID: "t1", Template: "statement", Data: &printdoc.Sheet{}, Day: today}

	pdf, err := query.NewRenderUnarchivedHandler(letterheadStub{&day}, pagesStub{&sheet}, converterStub{got: &page}).Handle(t.Context(), q)

	require.NoError(t, err)
	assert.Equal(t, []byte("%PDF"), pdf)
	assert.Equal(t, today, day)
	assert.Equal(t, "Acme", sheet.Letterhead.LegalName, "the letterhead is on the page")
	assert.Equal(t, printdoc.OrientationLandscape, page.Orientation)
}

func TestRenderUnarchived_PassesTheRendererBeingUnavailable(t *testing.T) {
	t.Parallel()
	var (
		day   time.Time
		sheet printdoc.Sheet
		page  printdoc.Page
	)
	q := query.RenderUnarchivedQuery{TenantID: "t1", Template: "statement", Data: &printdoc.Sheet{}}

	_, err := query.NewRenderUnarchivedHandler(letterheadStub{&day}, pagesStub{&sheet},
		converterStub{got: &page, err: printdoc.ErrRendererUnavailable}).Handle(t.Context(), q)

	assert.ErrorIs(t, err, printdoc.ErrRendererUnavailable)
}
