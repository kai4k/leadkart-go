//go:build integration

// SQL-CONTRACT COVERAGE for this file: documents.renditions — round trip, tenant scoping, the first rendition of a key wins, two racing
// prints end with one row.
//
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.

package adapters_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
)

func TestRenditionRepository_RoundTripAndFirstWins(t *testing.T) {
	t.Parallel()
	repo := adapters.NewRenditionRepository(pg.NewTransactor(sharedPG.Pool(t)))
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	key := rendition.Key{Kind: kind.Invoice, SourceID: uuid.NewString(), SourceVersion: 3, Variant: rendition.VariantShare, ParamsKey: "a..b"}
	build := func() *rendition.Rendition {
		r, err := rendition.New(rendition.ID(uuid.NewString()), tid, key, "INV/1", 2, []byte("<p>"), rendition.TriggerRequested,
			rendition.Author{MembershipID: memberid.ID(uuid.NewString())}, time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC))
		require.NoError(t, err)
		return r
	}
	first := build()
	require.NoError(t, repo.Add(t.Context(), first))
	require.ErrorIs(t, repo.Add(t.Context(), build()), rendition.ErrKeyTaken)

	byKey, err := repo.GetByKey(t.Context(), tid, key)
	require.NoError(t, err)
	assert.Equal(t, first, byKey)
	byID, err := repo.GetByID(t.Context(), tid, first.ID())
	require.NoError(t, err)
	assert.Equal(t, first, byID)
	_, err = repo.GetByKey(t.Context(), other, key)
	require.ErrorIs(t, err, rendition.ErrNotFound)
	_, err = repo.GetByID(t.Context(), other, first.ID())
	require.ErrorIs(t, err, rendition.ErrNotFound)
}

type raceSheet struct{}

func (raceSheet) Meta() printdoc.Meta     { return printdoc.Meta{Number: "INV/9"} }
func (raceSheet) Data() printdoc.Picturer { return printdoc.Sheet{} }

type raceWorld struct{ arrived *sync.WaitGroup }

func (raceWorld) Load(context.Context, printdoc.LoadQuery) (printdoc.Document, error) {
	return raceSheet{}, nil
}
func (raceWorld) CopyLabels(context.Context, tenancy.ID, kind.Slug) ([]string, error) {
	return nil, nil
}

// Render waits for the other print, so both miss the archive before either records.
func (w raceWorld) Render(string, printdoc.Picturer, []string) ([]byte, error) {
	w.arrived.Done()
	w.arrived.Wait()
	return []byte(uuid.NewString()), nil
}

func TestRender_TwoRacersShareOneRendition(t *testing.T) {
	t.Parallel()
	arrived := &sync.WaitGroup{}
	arrived.Add(2)
	world := raceWorld{arrived: arrived}
	h := command.NewRenderDocumentHandler(command.RenderDocumentDeps{
		Kinds:      kind.Registry{kind.Invoice: {Slug: kind.Invoice, Template: "t", TemplateVersion: 1}},
		Loaders:    printdoc.Loaders{kind.Invoice: world},
		Labels:     world,
		Pages:      world,
		Files:      adapters.NewFileRepository(pg.NewTransactor(sharedPG.Pool(t))),
		Renditions: adapters.NewRenditionRepository(pg.NewTransactor(sharedPG.Pool(t))),
		Now:        time.Now,
		NewID:      func() rendition.ID { return rendition.ID(uuid.NewString()) },
		Meter:      noop.NewMeterProvider().Meter("test"),
	})
	cmd := command.RenderDocumentCommand{
		TenantID: tenancy.ID(uuid.NewString()), Kind: kind.Invoice, SourceID: uuid.NewString(),
		Variant: rendition.VariantShare, Trigger: rendition.TriggerRequested,
	}

	var ids, bodies [2]string
	var errs [2]error
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			res, err := h.Handle(t.Context(), cmd)
			if errs[i] = err; err != nil {
				return
			}
			ids[i], bodies[i] = res.Rendition.ID().String(), string(res.HTML)
		})
	}
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, ids[0], ids[1])
	assert.Equal(t, bodies[0], bodies[1])
}
