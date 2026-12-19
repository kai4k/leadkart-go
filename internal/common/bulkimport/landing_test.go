package bulkimport_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

func TestLandingCodes_WireValues(t *testing.T) {
	t.Parallel()
	require.Equal(t, 200, bulkimport.MaxSourceKeyRunes)
	for got, want := range map[string]string{
		bulkimport.CodeDuplicateInWorkbook: "duplicate_in_workbook", bulkimport.CodeClashesWith: "clashes_with",
		bulkimport.CodeWaitingFor: "waiting_for", bulkimport.CodeParentDismissed: "parent_dismissed", bulkimport.CodeNotWhole: "not_whole",
		string(bulkimport.StateCreated): "created", string(bulkimport.StateIncomplete): "incomplete",
		string(bulkimport.StateAlreadyThere): "already_there", string(bulkimport.StateToFix): "to_fix",
		string(bulkimport.KindBatches): "batches", string(bulkimport.KindOpeningReceivables): "opening_receivables",
	} {
		require.Equal(t, want, got)
	}
}

// The workbook kinds land per row; users and the platform's contact upload keep the all-or-nothing contract (ADR 0081).
func TestKind_LandsPerRow(t *testing.T) {
	t.Parallel()
	for _, k := range bulkimport.Kinds() {
		want := k != bulkimport.KindUsers && k != bulkimport.KindPlatformContacts
		require.Equal(t, want, k.LandsPerRow(), k)
	}
	require.False(t, bulkimport.Kind("orders").LandsPerRow())
}

func TestLanded_NamesAFieldItsReasonsOrNotesName(t *testing.T) {
	t.Parallel()
	l := bulkimport.Landed{
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeRequired, Field: "name"}},
		Notes:   []completeness.Note{{Field: "phone", Code: completeness.NoteInvalid}},
	}
	require.True(t, l.Names("name"))
	require.True(t, l.Names("phone"))
	require.False(t, l.Names("city"))
}
