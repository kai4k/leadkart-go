package command

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A client that validates the answer refuses a whole chunk over one code the contract does not list.
func TestImportNoteCodesAreInTheContract(t *testing.T) {
	t.Parallel()
	spec, err := os.ReadFile("../../../../api/openapi.yaml")
	require.NoError(t, err)
	found := regexp.MustCompile(`(?s)\n    ImportNote:\n.*?\n        code: \{ type: string, enum: \[([^\]]+)\]`).FindSubmatch(spec)
	require.NotNil(t, found, "ImportNote.code enum")
	listed := strings.Split(string(found[1]), ", ")

	for _, code := range []string{
		NoteNoMember, NoteOwnerConflict, notePhoneSharedBlanked,
		noteMappedToOther, noteNextStepWaitingForOwner, noteDefaulted, noteLeadTerminal,
	} {
		require.Contains(t, listed, code)
	}
}
