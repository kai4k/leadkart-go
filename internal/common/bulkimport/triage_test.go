package bulkimport_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// keyed is a per-row kind's row as Triage sees it: a source key and a name cell.
type keyed struct{ key, name string }

func (r keyed) SourceKey() string { return r.key }
func (r keyed) Label() string     { return r.name }

// batchRow is a batches row: its name cell is the batch number ([bulkimport.LabelFieldOf]).
type batchRow struct{ keyed }

func TestTriage_DecidesInTheSpecOrder(t *testing.T) {
	t.Parallel()
	this, earlier := uuid.New(), uuid.New()
	rows := []keyed{{"", "A"}, {"S1", ""}, {"S1", "Alpha"}, {"S1", "Alpha again"}, {"S2", "Beta"}, {"S3", "Gamma"}, {"S4", "Delta"}, {strings.Repeat("k", 201), "Long"}}
	known := map[string]bulkimport.Known{"S2": {RecordID: "r2", ImportID: earlier}, "S3": {RecordID: "r3", ImportID: this}}
	got := bulkimport.Triage(bulkimport.KindSuppliers, this, rows, known, []string{"S4"})
	require.Len(t, got, len(rows))
	require.Equal(t, bulkimport.StateToFix, got[0].State)
	require.Equal(t, bulkimport.Reason{Code: "required", Field: "source_key"}, got[0].Reasons[0]) // empty key
	require.Equal(t, bulkimport.Reason{Code: "required", Field: "name"}, got[1].Reasons[0])       // empty name
	require.Equal(t, bulkimport.Landed{Index: 2, SourceKey: "S1"}, got[2])                        // first S1: the kind decides
	require.Equal(t, bulkimport.Reason{Code: "duplicate_in_workbook", Ref: &bulkimport.Ref{Kind: "suppliers", SourceKey: "S1"}}, got[3].Reasons[0])
	require.Equal(t, bulkimport.StateToFix, got[3].State)
	require.Equal(t, bulkimport.Landed{Index: 4, SourceKey: "S2", State: "already_there", ID: "r2"}, got[4])
	require.Equal(t, "duplicate_in_workbook", got[5].Reasons[0].Code) // claimed by this import
	require.Equal(t, "duplicate_in_workbook", got[6].Reasons[0].Code) // assumed by this run
	require.Equal(t, bulkimport.Reason{Code: "too_long", Field: "source_key"}, got[7].Reasons[0])
	for i, l := range got {
		require.Equal(t, i, l.Index)
	}
}

func TestTriage_TheNameCellIsTheKindsMember(t *testing.T) {
	t.Parallel()
	got := bulkimport.Triage(bulkimport.KindBatches, uuid.New(), []batchRow{{keyed{"B1", "  "}}}, nil, nil)
	require.Equal(t, []bulkimport.Reason{{Code: "required", Field: "batch_number"}}, got[0].Reasons)
}

func TestParents_Link(t *testing.T) {
	t.Parallel()
	p := bulkimport.Parents{Resolved: map[string]string{"P1": "id1"}, Assumed: map[string]bool{"P3": true}}
	id, r := p.Link(bulkimport.Ref{Kind: "products", SourceKey: "P1"})
	require.Equal(t, "id1", id)
	require.Nil(t, r)
	id, r = p.Link(bulkimport.Ref{Kind: "products", SourceKey: "P3"})
	require.Empty(t, id)
	require.Nil(t, r)
	_, r = p.Link(bulkimport.Ref{Kind: "products", SourceKey: "P9"})
	require.Equal(t, &bulkimport.Reason{Code: "waiting_for", Ref: &bulkimport.Ref{Kind: "products", SourceKey: "P9"}}, r)
}

// A parent key no ledger can hold (over 200 runes, holding U+0000) is the link cell's own problem: a
// to-fix reason the caller names the field of, never a wait no claim could end (and Postgres would
// refuse the NUL). A dry run and its commit answer alike.
func TestParents_LinkRefusesAKeyNoLedgerHolds(t *testing.T) {
	t.Parallel()
	var p bulkimport.Parents
	_, r := p.Link(bulkimport.Ref{Kind: "products", SourceKey: "P\x001"})
	require.Equal(t, &bulkimport.Reason{Code: "invalid_characters"}, r)
	_, r = p.Link(bulkimport.Ref{Kind: "products", SourceKey: strings.Repeat("p", 201)})
	require.Equal(t, &bulkimport.Reason{Code: "too_long"}, r)
}

func TestTally_CountsEachState(t *testing.T) {
	t.Parallel()
	rows := []bulkimport.Landed{{State: "created"}, {State: "created"}, {State: "incomplete"}, {State: "already_there"}, {State: "to_fix"}, {State: "to_fix"}, {State: "to_fix"}, {}}
	created, incomplete, alreadyThere, toFix := bulkimport.Tally(rows)
	require.Equal(t, []int{2, 1, 1, 3}, []int{created, incomplete, alreadyThere, toFix})
}

// A source key holding U+0000 is the key's own problem, as a blank or over-long one: no ledger column
// can hold it, so the row is to fix (and held with no key).
func TestTriage_AKeyHoldingNULIsToFix(t *testing.T) {
	t.Parallel()
	got := bulkimport.Triage(bulkimport.KindSuppliers, uuid.New(), []keyed{{"S\x001", "Alpha"}}, nil, nil)
	require.Equal(t, bulkimport.StateToFix, got[0].State)
	require.Equal(t, []bulkimport.Reason{{Code: "invalid_characters", Field: "source_key"}}, got[0].Reasons)
	require.Equal(t, "invalid_characters", bulkimport.SourceKeyCode("S\x001"))
	require.Empty(t, bulkimport.SourceKeyCode("S1"))
}

func TestWaitingFor_IsTheParentAReasonWaitsFor(t *testing.T) {
	t.Parallel()
	ref := bulkimport.Ref{Kind: "customer_accounts", SourceKey: "C9"}
	reasons := []bulkimport.Reason{{Code: "invalid", Field: "bill_date"}, {Code: "waiting_for", Field: "party_key", Ref: &ref}}
	got := bulkimport.WaitingFor(reasons)
	require.Equal(t, &ref, got)
	got.SourceKey = "C1"
	require.Equal(t, "C9", reasons[1].Ref.SourceKey, "the answer is a copy")
	require.Nil(t, bulkimport.WaitingFor([]bulkimport.Reason{{Code: "duplicate_in_workbook", Ref: &ref}}))
	require.Nil(t, bulkimport.WaitingFor(nil))
}

func TestTextReason(t *testing.T) {
	t.Parallel()
	_, bad := bulkimport.TextReason("bill_number", "INV-1", 5)
	require.False(t, bad)
	r, bad := bulkimport.TextReason("bill_number", "INV-100", 5)
	require.True(t, bad)
	require.Equal(t, bulkimport.Reason{Code: "too_long", Field: "bill_number"}, r)
	r, bad = bulkimport.TextReason("bill_number", "IN\x00V", 5)
	require.True(t, bad)
	require.Equal(t, bulkimport.Reason{Code: "invalid_characters", Field: "bill_number"}, r)
}

// A retry from the Import inbox lands a row its import held: a key that import claimed since (another
// row of it, a duplicate in the workbook) is already there, not a repeat (ADR 0081: the orphan row).
func TestTriageImport_ARetryRepeatsNoImport(t *testing.T) {
	t.Parallel()
	this := uuid.New()
	require.Equal(t, this, bulkimport.TriageImport(this, false))
	require.Equal(t, uuid.Nil, bulkimport.TriageImport(this, true))

	known := map[string]bulkimport.Known{"S1": {RecordID: "r1", ImportID: this}}
	got := bulkimport.Triage(bulkimport.KindSuppliers, bulkimport.TriageImport(this, true), []keyed{{"S1", "Alpha"}}, known, nil)
	require.Equal(t, bulkimport.StateAlreadyThere, got[0].State)
	require.Equal(t, "r1", got[0].ID)
}

// A chunk's landing claims its created and incomplete rows (key → record) and names the incomplete
// ones, so the inbox rows the claim resolves read how their record landed.
func TestLandingOf_ClaimsTheLandedRows(t *testing.T) {
	t.Parallel()
	holds := []bulkimport.Held{{SourceKey: "S4"}}
	l := bulkimport.LandingOf([]bulkimport.Landed{
		{SourceKey: "S1", State: bulkimport.StateCreated, ID: "r1"},
		{SourceKey: "S2", State: bulkimport.StateIncomplete, ID: "r2"},
		{SourceKey: "S3", State: bulkimport.StateAlreadyThere, ID: "r3"},
		{SourceKey: "S4", State: bulkimport.StateToFix},
	}, holds)
	require.Equal(t, map[string]string{"S1": "r1", "S2": "r2"}, l.Claims)
	require.Equal(t, map[string]bool{"S2": true}, l.Incomplete)
	require.Equal(t, holds, l.Holds)

	none := bulkimport.LandingOf([]bulkimport.Landed{{SourceKey: "S1", State: bulkimport.StateCreated, ID: "r1"}}, nil)
	require.Nil(t, none.Incomplete)
}

// The name cell's member is the kind's: batches name theirs batch_number, every other kind name. It
// is a fact of the published language, not a method a row implements (conformance L0 fix round 1:
// a kernel leaf declares no interface beyond its type-parameter constraints).
func TestLabelFieldOf_BatchesNameTheBatchNumber(t *testing.T) {
	t.Parallel()
	for k, want := range map[bulkimport.Kind]string{
		bulkimport.KindBatches:   "batch_number",
		bulkimport.KindSuppliers: "name",
		bulkimport.KindProducts:  "name",
		bulkimport.KindCustomers: "name",
	} {
		if got := bulkimport.LabelFieldOf(k); got != want {
			t.Errorf("LabelFieldOf(%s) = %q, want %q", k, got, want)
		}
	}
}
