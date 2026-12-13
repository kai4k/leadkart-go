package inbox_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

var (
	t0      = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	tenantA = tenant.ID("0190a000-0000-7000-8000-00000000000a")
	member  = importlog.Actor{MembershipID: membership.ID("0190a000-0000-7000-8000-0000000000aa")}
	staff   = importlog.Actor{OperatorPersonID: importlog.PersonID("0190a000-0000-7000-8000-0000000000ff")}
	parent  = &inbox.Ref{Kind: "products", SourceKey: "P9"}
	waiting = []inbox.Reason{{Code: "waiting_for", Ref: &inbox.Ref{Kind: "products", SourceKey: "P9"}}}
	fp1     = bytes.Repeat([]byte{1}, inbox.FingerprintBytes)
	fp2     = bytes.Repeat([]byte{2}, inbox.FingerprintBytes)
)

func input() inbox.NewRowInput {
	return inbox.NewRowInput{
		ID: inbox.ID("0190d000-0000-7000-8000-000000000001"), TenantID: tenantA, ImportID: "0190b000-0000-7000-8000-000000000001",
		Kind: "batches", SourceKey: "B1", Payload: []byte(`{"batch_number":"NX01","product_key":"P9","source_key":"B1"}`),
		Fingerprint: fp1, Reasons: waiting, WaitingFor: parent, Actor: staff, Now: t0,
	}
}

func newRow(t *testing.T) *inbox.Row {
	t.Helper()
	r, err := inbox.NewRow(input())
	require.NoError(t, err)
	return r
}

func TestNewRow_HoldsTheRowOpen(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	require.Equal(t, inbox.StatusOpen, r.Status())
	require.Equal(t, r.ImportID(), r.LastImportID())
	require.Equal(t, waiting, r.Reasons())
	require.Equal(t, parent, r.WaitingFor())
	require.Equal(t, fp1, r.Fingerprint())
	require.Equal(t, staff, r.CreatedBy())
	require.Equal(t, t0, r.CreatedAt())
	require.Equal(t, t0, r.UpdatedAt())
}

// The row's reasons are its own: changing the caller's slice (or a reason's ref) changes nothing held.
func TestNewRow_KeepsItsOwnReasons(t *testing.T) {
	t.Parallel()
	in := input()
	in.Reasons = []inbox.Reason{{Code: "waiting_for", Ref: &inbox.Ref{Kind: "products", SourceKey: "P9"}}}
	r, err := inbox.NewRow(in)
	require.NoError(t, err)
	in.Reasons[0].Ref.SourceKey = "P1"
	got := r.Reasons()
	require.Equal(t, "P9", got[0].Ref.SourceKey)
	got[0].Ref.SourceKey = "P2"
	require.Equal(t, "P9", r.Reasons()[0].Ref.SourceKey)
}

func TestNewRow_Invariants(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*inbox.NewRowInput){
		"no id":            func(in *inbox.NewRowInput) { in.ID = "" },
		"no tenant":        func(in *inbox.NewRowInput) { in.TenantID = "" },
		"no import":        func(in *inbox.NewRowInput) { in.ImportID = "" },
		"no kind":          func(in *inbox.NewRowInput) { in.Kind = " " },
		"key too long":     func(in *inbox.NewRowInput) { in.SourceKey = strings.Repeat("k", bulkimport.MaxSourceKeyRunes+1) },
		"no payload":       func(in *inbox.NewRowInput) { in.Payload = nil },
		"no fingerprint":   func(in *inbox.NewRowInput) { in.Fingerprint = nil },
		"short print":      func(in *inbox.NewRowInput) { in.Fingerprint = fp1[:8] },
		"no reason":        func(in *inbox.NewRowInput) { in.Reasons = nil },
		"a blank reason":   func(in *inbox.NewRowInput) { in.Reasons = []inbox.Reason{{Field: "mrp"}} },
		"waiting for none": func(in *inbox.NewRowInput) { in.WaitingFor = &inbox.Ref{Kind: "products"} },
		"no actor":         func(in *inbox.NewRowInput) { in.Actor = importlog.Actor{} },
		"two actors": func(in *inbox.NewRowInput) {
			in.Actor = importlog.Actor{MembershipID: member.MembershipID, OperatorPersonID: staff.OperatorPersonID}
		},
		"no time": func(in *inbox.NewRowInput) { in.Now = time.Time{} },
	} {
		in := input()
		change(&in)
		_, err := inbox.NewRow(in)
		require.ErrorIs(t, err, inbox.ErrInvalid, name)
	}
	// a row whose key is the problem (blank, or over the bound) is held without one
	in := input()
	in.SourceKey = ""
	_, err := inbox.NewRow(in)
	require.NoError(t, err)
}

func TestRow_EditKeepsTheSourceKey(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	edited := []byte(`{"batch_number":"NX01","product_key":"P1","source_key":"B1"}`)
	require.NoError(t, r.Edit(edited, fp2, "B1", member, t0.Add(time.Minute)))
	require.Equal(t, edited, r.Payload())
	require.Equal(t, fp2, r.Fingerprint())
	require.Equal(t, t0.Add(time.Minute), r.UpdatedAt())

	require.ErrorIs(t, r.Edit(edited, fp2, "B2", member, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Edit(edited, fp2, "", member, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Edit(nil, fp2, "B1", member, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Edit(edited, nil, "B1", member, t0), inbox.ErrInvalid)
}

// The row records its last editor and when (owner decision 2026-12-13, ADR 0087): exactly one of a
// member or an operator person, like the dismisser. A row never edited names none.
func TestRow_EditRecordsTheLastEditor(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	require.Equal(t, importlog.Actor{}, r.EditedBy())
	require.True(t, r.EditedAt().IsZero())

	edited := []byte(`{"batch_number":"NX02","product_key":"P9","source_key":"B1"}`)
	require.ErrorIs(t, r.Edit(edited, fp2, "B1", importlog.Actor{}, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Edit(edited, fp2, "B1", importlog.Actor{MembershipID: member.MembershipID, OperatorPersonID: staff.OperatorPersonID}, t0), inbox.ErrInvalid)
	require.Equal(t, importlog.Actor{}, r.EditedBy(), "a refused edit names no editor")

	require.NoError(t, r.Edit(edited, fp2, "B1", member, t0.Add(time.Minute)))
	require.Equal(t, member, r.EditedBy())
	require.Equal(t, t0.Add(time.Minute), r.EditedAt())
	require.NoError(t, r.Edit(edited, fp2, "B1", staff, t0.Add(2*time.Minute)))
	require.Equal(t, staff, r.EditedBy(), "the last editor wins")
	require.Equal(t, t0.Add(2*time.Minute), r.EditedAt())
	snap := r.Snapshot()
	require.Equal(t, staff, inbox.UnmarshalFromDB(snap).EditedBy(), "the editor survives the store")
}

// A row held without a key (the key was the problem) takes the valid key its edit names.
func TestRow_EditOfAKeylessRowNamesItsKey(t *testing.T) {
	t.Parallel()
	in := input()
	in.SourceKey = ""
	r, err := inbox.NewRow(in)
	require.NoError(t, err)
	require.ErrorIs(t, r.Edit([]byte(`{"source_key":" "}`), fp2, " ", member, t0), inbox.ErrInvalid)
	long := strings.Repeat("k", bulkimport.MaxSourceKeyRunes+1)
	require.ErrorIs(t, r.Edit([]byte(`{}`), fp2, long, member, t0), inbox.ErrInvalid)
	require.NoError(t, r.Edit([]byte(`{"source_key":"B7"}`), fp2, "B7", member, t0))
	require.Equal(t, "B7", r.SourceKey())
}

func TestRow_Resolve(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	require.ErrorIs(t, r.Resolve("", inbox.LandedCreated, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Resolve("rec1", "to_fix", t0), inbox.ErrInvalid)
	require.NoError(t, r.Resolve("rec1", inbox.LandedIncomplete, t0.Add(time.Minute)))
	require.Equal(t, inbox.StatusResolved, r.Status())
	require.Equal(t, "rec1", r.RecordID())
	require.Equal(t, inbox.LandedIncomplete, r.ResolvedState())
	require.ErrorIs(t, r.Resolve("rec2", inbox.LandedCreated, t0), inbox.ErrClosed)
	require.ErrorIs(t, r.Edit(r.Payload(), fp2, "B1", member, t0), inbox.ErrClosed)
}

func TestRow_DismissKeepsTheRowWithItsReason(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	require.ErrorIs(t, r.Dismiss("  ", member, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Dismiss(strings.Repeat("x", inbox.MaxDismissReasonRunes+1), member, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Dismiss("a\u200bb", member, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Dismiss("Duplicate", importlog.Actor{}, t0), inbox.ErrInvalid)

	require.NoError(t, r.Dismiss(" Duplicate of NEMOCIN 500 ", member, t0.Add(time.Minute)))
	require.Equal(t, inbox.StatusDismissed, r.Status())
	require.Equal(t, "Duplicate of NEMOCIN 500", r.DismissReason())
	require.Equal(t, member, r.DismissedBy())
	require.Equal(t, waiting, r.Reasons())
	require.ErrorIs(t, r.Edit([]byte(`{"source_key":"B1"}`), fp2, "B1", member, t0), inbox.ErrClosed)
	require.ErrorIs(t, r.Dismiss("again", member, t0), inbox.ErrClosed)
	require.ErrorIs(t, r.ParentDismissed(t0), inbox.ErrClosed)
}

func TestRow_ParentDismissed(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	require.NoError(t, r.ParentDismissed(t0.Add(time.Minute)))
	require.Equal(t, []inbox.Reason{{Code: inbox.CodeParentDismissed, Ref: parent}}, r.Reasons(), "the reason names the dismissed parent")
	require.Equal(t, inbox.StatusOpen, r.Status())
	require.Equal(t, t0.Add(time.Minute), r.UpdatedAt())
}

func TestUnmarshalFromDB_RoundTrips(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	require.NoError(t, r.Dismiss("not ours", member, t0.Add(time.Minute)))
	back := inbox.UnmarshalFromDB(r.Snapshot())
	require.Equal(t, r, back)
	require.Equal(t, 0, back.Version())
}

// The author rule is completeness.CheckAuthor's, for the row's holder and its dismisser alike.
func TestRow_AuthorIsCheckAuthors(t *testing.T) {
	t.Parallel()
	in := input()
	in.Actor = importlog.Actor{}
	_, err := inbox.NewRow(in)
	require.ErrorIs(t, err, completeness.ErrAuthor)
	require.ErrorIs(t, newRow(t).Dismiss("Duplicate", importlog.Actor{OperatorPersonID: "not-a-uuid"}, t0), completeness.ErrAuthor)
}

// A retry that leaves the row to fix gives it the retry's reasons and the parent it now waits for (or
// none); it stays open. A closed row is not retried, and a to-fix row always has a reason.
func TestRow_Recheck(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	clash := []inbox.Reason{{Code: "clashes_with", Field: "sku", RecordID: "0190e000-0000-7000-8000-000000000001"}}
	require.NoError(t, r.Recheck(clash, nil, t0.Add(time.Hour)))
	require.Equal(t, inbox.StatusOpen, r.Status())
	require.Equal(t, clash, r.Reasons())
	require.Nil(t, r.WaitingFor())
	require.Equal(t, t0.Add(time.Hour), r.UpdatedAt())

	require.ErrorIs(t, r.Recheck(nil, nil, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.Recheck(waiting, &inbox.Ref{Kind: "products"}, t0), inbox.ErrInvalid)
	require.NoError(t, r.Resolve("0190e000-0000-7000-8000-000000000002", inbox.LandedCreated, t0))
	require.ErrorIs(t, r.Recheck(waiting, parent, t0), inbox.ErrClosed)
}

func TestRow_HeldAgainRefreshesReasonsAndTheLastImport(t *testing.T) {
	t.Parallel()
	r := newRow(t)
	clash := []inbox.Reason{{Code: "clashes_with", Field: "batch_number", RecordID: "r7"}}
	later := "0190b000-0000-7000-8000-000000000002"
	require.NoError(t, r.HeldAgain(later, clash, nil, t0.Add(time.Hour)))
	require.Equal(t, clash, r.Reasons())
	require.Nil(t, r.WaitingFor())
	require.Equal(t, later, r.LastImportID())
	require.Equal(t, "0190b000-0000-7000-8000-000000000001", r.ImportID(), "the first import still counts the row")
	require.Equal(t, t0.Add(time.Hour), r.UpdatedAt())

	require.ErrorIs(t, r.HeldAgain("", clash, nil, t0), inbox.ErrInvalid)
	require.ErrorIs(t, r.HeldAgain(later, nil, nil, t0), inbox.ErrInvalid, "a to-fix row has a reason")
	require.NoError(t, r.Dismiss("not ours", staff, t0))
	require.ErrorIs(t, r.HeldAgain(later, clash, nil, t0), inbox.ErrClosed)
}
