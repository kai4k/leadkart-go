package customeraccount

import (
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Source is how an account came to be: the closed list of the Registered events.
type Source string

// The sources of a customer account.
const (
	// SourceManual: a person set the customer's terms, limit or hold.
	SourceManual Source = "manual"
	// SourceImport: a workbook import created it.
	SourceImport Source = "import"
)

// Registered is recorded by both factories when an account is made: the repository's drain turns every
// one of a transaction into one batched integration event ([Account.PullEvents]).
type Registered struct {
	TenantID tenant.ID
	LeadID   string
	Source   Source
	// Origin is the import that landed it and its row's source key; zero for a manual account.
	Origin bulkimport.Origin
}

func (a *Account) record(e Registered) { a.events = append(a.events, e) }

// PullEvents returns the domain events recorded since load and clears them.
func (a *Account) PullEvents() []Registered {
	out := a.events
	a.events = nil
	return out
}
