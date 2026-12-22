//go:build integration

// SQL-CONTRACT COVERAGE for this file: documents.renditions — round trip, tenant scoping, the first rendition of a key wins, two racing
// prints end with one row.
//
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.

package adapters_test

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestRenditionRepository_RoundTripAndFirstWins(t *testing.T) {
	t.Parallel()
	repo := adapters.NewRenditionRepository(pg.NewTransactor(sharedPG.Pool(t)))
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	key := rendition.Key{Kind: kind.Invoice, SourceID: uuid.NewString(), SourceVersion: 3, Variant: rendition.VariantShare, ParamsKey: "a..b"}
	build := func() *rendition.Rendition {
		r, err := rendition.New(rendition.ID(uuid.NewString()), tid, key, "INV/1", 2, []byte("%PDF"), 4, rendition.TriggerRequested,
			rendition.Author{MembershipID: membership.ID(uuid.NewString())}, time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC))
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
func (raceWorld) CopyLabels(context.Context, tenant.ID, kind.Slug) ([]string, error) { return nil, nil }
func (raceWorld) Render(string, printdoc.Picturer, string) (printdoc.Page, error) {
	return printdoc.Page{}, nil
}

// Convert waits for the other print, so both miss the archive before either records.
func (w raceWorld) Convert(context.Context, printdoc.Page) ([]byte, error) {
	w.arrived.Done()
	w.arrived.Wait()
	return []byte(uuid.NewString()), nil
}
func (raceWorld) Merge(context.Context, [][]byte) ([]byte, error) { return nil, nil }

type sharedObjects struct {
	mu    sync.Mutex
	bytes map[string]string
}

func (s *sharedObjects) Put(_ context.Context, key string, body []byte, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bytes[key] = string(body)
	return nil
}

func (s *sharedObjects) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return io.NopCloser(strings.NewReader(s.bytes[key])), int64(len(s.bytes[key])), nil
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
		Renderer:   world,
		Store:      &sharedObjects{bytes: map[string]string{}},
		Renditions: adapters.NewRenditionRepository(pg.NewTransactor(sharedPG.Pool(t))),
		Now:        time.Now,
		NewID:      func() rendition.ID { return rendition.ID(uuid.NewString()) },
		Meter:      noop.NewMeterProvider().Meter("test"),
	})
	cmd := command.RenderDocumentCommand{
		TenantID: tenant.ID(uuid.NewString()), Kind: kind.Invoice, SourceID: uuid.NewString(),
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
			defer func() { _ = res.Body.Close() }()
			body, err := io.ReadAll(res.Body)
			ids[i], bodies[i], errs[i] = res.Rendition.ID().String(), string(body), err
		})
	}
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, ids[0], ids[1])
	assert.Equal(t, bodies[0], bodies[1])
}
