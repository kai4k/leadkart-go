// Package app holds the documents module's use cases and the ports they need (ADR 0091).
package app

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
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
	// PrintDocument reads what a document prints.
	PrintDocument query.PrintDocumentHandler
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

// Deps is what the module is composed over.
type Deps struct {
	Files      file.Repository
	ShareLinks sharelink.Repository
	Names      NameReader
	Store      ObjectStore
	Kinds      kind.Registry
	Loaders    printdoc.Loaders
	Labels     printdoc.LabelReader
	LeadTeam   TeamReader
	Now        func() time.Time
}

// New composes the module.
func New(d Deps) Application {
	reader := query.NewPrintDocumentHandler(d.Kinds, d.Loaders, d.Labels)
	return Application{
		Kinds:    d.Kinds,
		Now:      d.Now,
		LeadTeam: d.LeadTeam,
		Commands: Commands{
			UploadFile:      command.NewUploadFileHandler(d.Files, d.Store, d.Now, newFileID),
			CreateShareLink: command.NewCreateShareLinkHandler(reader, d.ShareLinks, d.Now, newShareLinkID, rand.Reader),
			RevokeShareLink: command.NewRevokeShareLinkHandler(d.Loaders, d.ShareLinks, d.Now),
		},
		Queries: Queries{
			GetFile:        query.NewGetFileHandler(d.Files),
			FileContent:    query.NewFileContentHandler(d.Files, d.Store),
			FileInfo:       query.NewFileInfoHandler(d.Files),
			ShareLinks:     query.NewShareLinksHandler(d.Loaders, d.ShareLinks, d.Names),
			SharedDocument: query.NewSharedDocumentHandler(d.ShareLinks, reader),
			PrintDocument:  reader,
		},
	}
}

func newFileID() file.ID { return file.ID(ids.NewV7().String()) }

func newShareLinkID() sharelink.ID { return sharelink.ID(ids.NewV7().String()) }
