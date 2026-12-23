// Package documents is the documents bounded context (ADR 0091): the images of a company's
// letterhead, the archive of rendered documents (invoices, credit notes, receipts and the rest) and
// the expiring links they are shared by.
//
// The module owns schema `documents` and its objects in the S3 store. It owns no business record:
// what a document says is read from the owning module through a source (internal/host/bridges), and
// the first rendition of a version is archived and served ever after.
//
//	app       the ports to the object store and the renderer, commands and queries
//	adapters  the S3 object store
package documents
