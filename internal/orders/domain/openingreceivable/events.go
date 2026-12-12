package openingreceivable

import (
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Source is how an entry came to be posted: the closed list of the Registered events.
type Source string

// The sources of an opening receivable.
const (
	// SourceManual: a person posted it.
	SourceManual Source = "manual"
	// SourceImport: a workbook import landed it.
	SourceImport Source = "import"
)

// Registered is recorded by both factories when an entry is posted: the repository's drain turns every
// one of a transaction into one batched integration event ([OpeningReceivable.PullEvents]). Its
// integration event is named for what happened to the books: opening receivables posted.
type Registered struct {
	TenantID     tenant.ID
	ReceivableID ID
	LeadID       string
	OpenPaise    int64
	Source       Source
	// Origin is the import that landed it and its row's source key; zero for an entry posted by hand.
	Origin bulkimport.Origin
}

func (o *OpeningReceivable) record(e Registered) { o.events = append(o.events, e) }

// PullEvents returns the domain events recorded since it was made and clears them.
func (o *OpeningReceivable) PullEvents() []Registered {
	out := o.events
	o.events = nil
	return out
}
