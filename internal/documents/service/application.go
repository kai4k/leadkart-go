// Package service composes the Documents module: its own repositories and templates, with every
// other module and the outside systems behind interfaces the module owns.
package service

import (
	"fmt"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/adapters/render"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// Neighbours is what Documents needs from outside the module.
type Neighbours struct {
	Store       app.ObjectStore
	Renderer    app.PDFRenderer
	Names       app.NameReader
	Loaders     printdoc.Loaders
	Letterheads app.LetterheadReader
	Labels      printdoc.LabelReader
	LeadTeam    app.TeamReader
}

// NewApplication builds the module over tx.
func NewApplication(tx *pg.Transactor, now func() time.Time, n Neighbours) (app.Application, error) {
	kit, err := render.New()
	if err != nil {
		return app.Application{}, fmt.Errorf("document templates: %w", err)
	}
	return app.New(app.Deps{
		Files:       adapters.NewFileRepository(tx),
		Renditions:  adapters.NewRenditionRepository(tx),
		ShareLinks:  adapters.NewShareLinkRepository(tx),
		Names:       n.Names,
		Store:       n.Store,
		Renderer:    n.Renderer,
		Pages:       kit,
		Kinds:       kind.Registered(),
		Loaders:     n.Loaders,
		Letterheads: n.Letterheads,
		Labels:      n.Labels,
		LeadTeam:    n.LeadTeam,
		Now:         now,
		Meter:       otel.GetMeterProvider().Meter("leadkart/api"),
	}), nil
}
