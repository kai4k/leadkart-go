package bulkimport_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// CheckStart is what every per-row kind checks of a chunk before anything is read or spent, in order:
// exactly one author, a retry's import, a commit's command id. The budget is the port's to spend.
func TestCheckStart(t *testing.T) {
	t.Parallel()
	member := bulkimport.Actor{MembershipID: uuid.New()}
	imp, cmd := uuid.New(), uuid.New()
	for _, tc := range []struct {
		name string
		s    bulkimport.Start
		want error
	}{
		{"a dry run", bulkimport.Start{Actor: member, ImportID: imp, DryRun: true}, nil},
		{"a dry run without its import (the port mints one)", bulkimport.Start{Actor: member, DryRun: true}, nil},
		{"a commit", bulkimport.Start{Actor: member, ImportID: imp, CommandID: cmd}, nil},
		{"a retry", bulkimport.Start{Actor: member, ImportID: imp, Retry: true}, nil},
		{"no author", bulkimport.Start{ImportID: imp, DryRun: true}, completeness.ErrAuthor},
		{"two authors", bulkimport.Start{Actor: bulkimport.Actor{MembershipID: uuid.New(), OperatorPersonID: uuid.New()}, ImportID: imp, DryRun: true}, completeness.ErrAuthor},
		{"a retry without its import", bulkimport.Start{Actor: member, Retry: true}, bulkimport.ErrRetryWithoutImport},
		{"a commit without a command id", bulkimport.Start{Actor: member, ImportID: imp}, bulkimport.ErrCommandIDRequired},
	} {
		err := bulkimport.CheckStart(tc.s)
		if tc.want == nil {
			require.NoError(t, err, tc.name)
		} else {
			require.ErrorIs(t, err, tc.want, tc.name)
		}
	}
}
