// Package app holds the documents module's use cases and the ports they need (ADR 0091).
package app

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
)

// Application is the documents facade.
type Application struct {
	Commands Commands
	Queries  Queries
	// Kinds is the documents this build prints.
	Kinds kind.Registry
	// LeadTeam answers who reports to a member, for the team tier of a kind's lead scope.
	LeadTeam TeamReader
}

// Commands aggregates the command handlers.
type Commands struct {
	UploadFile     command.UploadFileHandler
	RenderDocument command.RenderDocumentHandler
}

// Queries aggregates the query handlers.
type Queries struct {
	GetFile     query.GetFileHandler
	FileContent query.FileContentHandler
	// FileInfo answers another module which purpose a file has.
	FileInfo query.FileInfoHandler
}

// TeamReader reads the reporting tree under a member.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// Deps is what the module is composed over.
type Deps struct {
	Files      file.Repository
	Renditions rendition.Repository
	Store      ObjectStore
	Renderer   PDFRenderer
	Pages      PageLayouter
	Kinds      kind.Registry
	Loaders    printdoc.Loaders
	Labels     printdoc.LabelReader
	LeadTeam   TeamReader
	Now        func() time.Time
	Meter      metric.Meter
}

// New composes the module.
func New(d Deps) Application {
	return Application{
		Kinds:    d.Kinds,
		LeadTeam: d.LeadTeam,
		Commands: Commands{
			UploadFile: command.NewUploadFileHandler(d.Files, d.Store, d.Now, newFileID),
			RenderDocument: command.NewRenderDocumentHandler(command.RenderDocumentDeps{
				Kinds: d.Kinds, Loaders: d.Loaders, Labels: d.Labels, Pages: d.Pages, Renderer: d.Renderer,
				Store: d.Store, Renditions: d.Renditions, Now: d.Now, NewID: newRenditionID, Meter: d.Meter,
			}),
		},
		Queries: Queries{
			GetFile:     query.NewGetFileHandler(d.Files),
			FileContent: query.NewFileContentHandler(d.Files, d.Store),
			FileInfo:    query.NewFileInfoHandler(d.Files),
		},
	}
}

func newFileID() file.ID { return file.ID(ids.NewV7().String()) }

func newRenditionID() rendition.ID { return rendition.ID(ids.NewV7().String()) }
