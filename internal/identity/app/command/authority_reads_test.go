package command_test

import (
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"testing"
)

// The approver queues in app/query read the authority facts through this read model; the write side
// never imports the query package, so the contract is pinned here.
var _ query.ApproverAuthorityReadModel = command.AuthorityReads{}

func TestNewAuthorityReads_PanicsOnNilDependencies(t *testing.T) {
	t.Parallel()
	requirePanics(t, map[string]func(){
		"AuthorityReads": func() { command.NewAuthorityReads(nil, nil, nil) },
	})
}
