package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// The approver queues in app/query read the authority facts through this read model; the write side
// never imports the query package, so the contract is pinned here.
var _ query.ApproverAuthorityReadModel = command.AuthorityReads{}

func TestNewAuthorityReads_RequiresItsRepositories(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("want a panic")
		}
	}()
	command.NewAuthorityReads(nil, nil, nil)
}
