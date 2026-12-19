// Package app holds the documents module's use cases and the ports they need (ADR 0091).
package app

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// Application is the documents facade.
type Application struct {
	Commands Commands
	Queries  Queries
}

// Commands aggregates the command handlers.
type Commands struct {
	UploadFile command.UploadFileHandler
}

// Queries aggregates the query handlers.
type Queries struct {
	GetFile     query.GetFileHandler
	FileContent query.FileContentHandler
	// FileInfo answers another module which purpose a file has.
	FileInfo query.FileInfoHandler
}

// New composes the module over its file records, object store and clock.
func New(files file.Repository, store ObjectStore, now func() time.Time) Application {
	return Application{
		Commands: Commands{UploadFile: command.NewUploadFileHandler(files, store, now, newFileID)},
		Queries: Queries{
			GetFile:     query.NewGetFileHandler(files),
			FileContent: query.NewFileContentHandler(files, store),
			FileInfo:    query.NewFileInfoHandler(files),
		},
	}
}

func newFileID() file.ID { return file.ID(ids.NewV7().String()) }
