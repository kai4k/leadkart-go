// Package documents is the documents bounded context (ADR 0091): the images of a company's
// letterhead, what invoices, credit notes, receipts and the rest print, and the expiring links they
// are shared by.
//
// The module owns schema `documents` and its objects in the object store. It owns no business record:
// what a document says is read from the owning module through a source (internal/host/bridges) on
// every print; the web draws the page.
//
//	app       the ports to the object store, commands and queries
//	adapters  the Postgres repositories
package documents
