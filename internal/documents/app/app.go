// Package app holds the documents module's use cases and the ports they need (ADR 0091).
package app

import (
	"context"
	"crypto/rand"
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
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Application is the documents facade.
type Application struct {
	Commands Commands
	Queries  Queries
	// Kinds is the documents this build prints.
	Kinds kind.Registry
	// LeadTeam answers who reports to a member, for the team tier of a kind's lead scope.
	LeadTeam TeamReader
	// Now is the clock of the composition root, for what a port stamps.
	Now func() time.Time
}

// Commands aggregates the command handlers.
type Commands struct {
	UploadFile      command.UploadFileHandler
	RenderDocument  command.RenderDocumentHandler
	CreateShareLink command.CreateShareLinkHandler
	RevokeShareLink command.RevokeShareLinkHandler
}

// Queries aggregates the query handlers.
type Queries struct {
	GetFile     query.GetFileHandler
	FileContent query.FileContentHandler
	// FileInfo answers another module which purpose a file has.
	FileInfo       query.FileInfoHandler
	ShareLinks     query.ShareLinksHandler
	SharedDocument query.SharedDocumentHandler
	// RenderUnarchived prints a statement or a report, which is not kept.
	RenderUnarchived query.RenderUnarchivedHandler
}

// TeamReader reads the reporting tree under a member.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// NameReader names members of a company; a leaver still has a name.
type NameReader interface {
	MemberNames(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]string, error)
}

// LetterheadReader reads the company's letterhead as of a day.
type LetterheadReader interface {
	Letterhead(ctx context.Context, tenantID tenant.ID, day time.Time) (printdoc.Letterhead, error)
}

// Deps is what the module is composed over.
type Deps struct {
	Files       file.Repository
	Renditions  rendition.Repository
	ShareLinks  sharelink.Repository
	Names       NameReader
	Store       ObjectStore
	Renderer    PDFRenderer
	Pages       PageLayouter
	Kinds       kind.Registry
	Loaders     printdoc.Loaders
	Letterheads LetterheadReader
	Labels      printdoc.LabelReader
	LeadTeam    TeamReader
	Now         func() time.Time
	Meter       metric.Meter
}

// New composes the module.
func New(d Deps) Application {
	render := command.NewRenderDocumentHandler(command.RenderDocumentDeps{
		Kinds: d.Kinds, Loaders: d.Loaders, Labels: d.Labels, Pages: d.Pages, Renderer: d.Renderer,
		Store: d.Store, Renditions: d.Renditions, Now: d.Now, NewID: newRenditionID, Meter: d.Meter,
	})
	return Application{
		Kinds:    d.Kinds,
		Now:      d.Now,
		LeadTeam: d.LeadTeam,
		Commands: Commands{
			UploadFile:      command.NewUploadFileHandler(d.Files, d.Store, d.Now, newFileID),
			RenderDocument:  render,
			CreateShareLink: command.NewCreateShareLinkHandler(render, d.ShareLinks, d.Now, newShareLinkID, rand.Reader),
			RevokeShareLink: command.NewRevokeShareLinkHandler(d.Loaders, d.ShareLinks, d.Now),
		},
		Queries: Queries{
			GetFile:          query.NewGetFileHandler(d.Files),
			FileContent:      query.NewFileContentHandler(d.Files, d.Store),
			FileInfo:         query.NewFileInfoHandler(d.Files),
			ShareLinks:       query.NewShareLinksHandler(d.Loaders, d.ShareLinks, d.Names),
			SharedDocument:   query.NewSharedDocumentHandler(d.ShareLinks, d.Renditions, d.Store),
			RenderUnarchived: query.NewRenderUnarchivedHandler(d.Letterheads, d.Pages, d.Renderer),
		},
	}
}

func newFileID() file.ID { return file.ID(ids.NewV7().String()) }

func newRenditionID() rendition.ID { return rendition.ID(ids.NewV7().String()) }
func newShareLinkID() sharelink.ID { return sharelink.ID(ids.NewV7().String()) }
