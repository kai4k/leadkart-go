// Package service composes the Documents module: its own repositories and templates, with every
// other module and the outside systems behind interfaces the module owns.
package service

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// Neighbours is what Documents needs from outside the module.
type Neighbours struct {
	Store    app.ObjectStore
	Names    app.NameReader
	Loaders  printdoc.Loaders
	Labels   printdoc.LabelReader
	LeadTeam app.TeamReader
}

// NewApplication builds the module over tx.
func NewApplication(tx *pg.Transactor, now func() time.Time, n Neighbours) app.Application {
	return app.New(app.Deps{
		Files:      adapters.NewFileRepository(tx),
		ShareLinks: adapters.NewShareLinkRepository(tx),
		Names:      n.Names,
		Store:      n.Store,
		Kinds:      kind.Registered(),
		Loaders:    n.Loaders,
		Labels:     n.Labels,
		LeadTeam:   n.LeadTeam,
		Now:        now,
	})
}
