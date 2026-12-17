package creditapplication_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
)

var (
	now       = time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)
	appliedOn = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
)

func newID() string { return ids.NewV7().String() }

func newAppID() creditapplication.ID { return creditapplication.ID(newID()) }

func member() creditapplication.Author {
	return creditapplication.Author{MembershipID: membership.ID(newID())}
}

func inv(amount int64) creditapplication.Line {
	return creditapplication.Line{TargetKind: creditapplication.TargetInvoice, TargetID: newID(), AmountPaise: amount}
}

func input(lines ...creditapplication.Line) creditapplication.NewInput {
	return creditapplication.NewInput{TenantID: tenant.ID(newID()), PartyID: newID(), SourceKind: creditapplication.SourceReceipt,
		SourceID: newID(), AppliedOn: appliedOn, Lines: lines, Author: member(), Now: now, NewID: newAppID}
}

func TestNewBatch_Invariants(t *testing.T) {
	t.Parallel()
	tooMany := make([]creditapplication.Line, settlement.MaxApplications+1)
	for i := range tooMany {
		tooMany[i] = inv(1)
	}
	twice := inv(10)
	for name, mutate := range map[string]func(*creditapplication.NewInput){
		"no lines":           func(in *creditapplication.NewInput) { in.Lines = nil },
		"101 lines":          func(in *creditapplication.NewInput) { in.Lines = tooMany },
		"a target twice":     func(in *creditapplication.NewInput) { in.Lines = []creditapplication.Line{twice, twice} },
		"amount 0":           func(in *creditapplication.NewInput) { in.Lines = []creditapplication.Line{inv(0)} },
		"a negative amount":  func(in *creditapplication.NewInput) { in.Lines = []creditapplication.Line{inv(-1)} },
		"target is source":   func(in *creditapplication.NewInput) { in.Lines[0].TargetID = in.SourceID },
		"both author fields": func(in *creditapplication.NewInput) { in.Author.OperatorPersonID = newID() },
		"no author":          func(in *creditapplication.NewInput) { in.Author = creditapplication.Author{} },
		"an unknown source":  func(in *creditapplication.NewInput) { in.SourceKind = "cheque" },
		"an unknown target":  func(in *creditapplication.NewInput) { in.Lines[0].TargetKind = "order" },
		"a target not uuid":  func(in *creditapplication.NewInput) { in.Lines[0].TargetID = "b-1" },
		"a source not uuid":  func(in *creditapplication.NewInput) { in.SourceID = "p-1" },
		"a party not uuid":   func(in *creditapplication.NewInput) { in.PartyID = "" },
		"no applied_on":      func(in *creditapplication.NewInput) { in.AppliedOn = time.Time{} },
		"no id factory":      func(in *creditapplication.NewInput) { in.NewID = nil },
	} {
		in := input(inv(10), inv(20))
		mutate(&in)
		_, err := creditapplication.NewBatch(in)
		require.ErrorIs(t, err, creditapplication.ErrInvalid, name)
	}

	same := newID()
	b, err := creditapplication.NewBatch(input(inv(6000), inv(4000),
		creditapplication.Line{TargetKind: creditapplication.TargetInvoice, TargetID: same, AmountPaise: 1},
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: same, AmountPaise: 2}))
	require.NoError(t, err, "a bill and an opening of one id are two targets")
	require.EqualValues(t, 10003, b.TotalPaise())
	require.Len(t, b.Applications(), 4)

	op := input(inv(5))
	op.Author = creditapplication.Author{OperatorPersonID: newID()}
	_, err = creditapplication.NewBatch(op)
	require.NoError(t, err, "an operator's person is an author")
}

func TestNewBatch_EachApplicationCarriesTheWrite(t *testing.T) {
	t.Parallel()
	in := input(inv(6000), creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: newID(), AmountPaise: 4000})
	in.AppliedOn = time.Date(2026, 12, 14, 18, 45, 0, 0, time.UTC)
	b, err := creditapplication.NewBatch(in)
	require.NoError(t, err)
	apps := b.Applications()
	for i, a := range apps {
		require.NotEmpty(t, a.ID())
		require.Equal(t, in.TenantID, a.TenantID())
		require.Equal(t, in.PartyID, a.PartyID())
		require.Equal(t, in.SourceKind, a.SourceKind())
		require.Equal(t, in.SourceID, a.SourceID())
		require.Equal(t, in.Lines[i].TargetKind, a.TargetKind())
		require.Equal(t, in.Lines[i].TargetID, a.TargetID())
		require.Equal(t, in.Lines[i].AmountPaise, a.AmountPaise())
		require.Equal(t, appliedOn, a.AppliedOn(), "a calendar date")
		require.Equal(t, now, a.CreatedAt())
		require.Equal(t, in.Author, a.Author())
		require.Empty(t, a.ReversesID())
		require.Empty(t, a.Reason())
		require.Empty(t, a.ReversedByID())
	}
	require.NotEqual(t, apps[0].ID(), apps[1].ID())
}

func TestNewBatch_RecordsOneAppliedEvent(t *testing.T) {
	t.Parallel()
	in := input(inv(1), inv(2), inv(3))
	b, err := creditapplication.NewBatch(in)
	require.NoError(t, err)
	evs := b.PullEvents()
	require.Len(t, evs, 1)
	ev, ok := evs[0].(creditapplication.Applied)
	require.True(t, ok)
	require.Equal(t, in.TenantID, ev.TenantID)
	require.Equal(t, in.PartyID, ev.PartyID)
	require.Equal(t, in.SourceKind, ev.SourceKind)
	require.Equal(t, in.SourceID, ev.SourceID)
	require.Equal(t, now, ev.At)
	require.Len(t, ev.Items, 3)
	for i, it := range ev.Items {
		require.Equal(t, b.Applications()[i].ID(), it.ApplicationID)
		require.Equal(t, in.Lines[i].TargetKind, it.TargetKind)
		require.Equal(t, in.Lines[i].TargetID, it.TargetID, "line order")
		require.Equal(t, in.Lines[i].AmountPaise, it.AmountPaise)
	}
	require.Empty(t, b.PullEvents(), "drained")
}

// applied is one stored application, as the repository rehydrates it.
func applied(reversesID, reversedByID creditapplication.ID) *creditapplication.Application {
	reason := ""
	if reversesID != "" {
		reason = "wrong bill"
	}
	return creditapplication.UnmarshalFromDB(creditapplication.Snapshot{ID: newAppID(), TenantID: tenant.ID(newID()), PartyID: newID(),
		SourceKind: creditapplication.SourceInvoice, SourceID: newID(), TargetKind: creditapplication.TargetInvoice, TargetID: newID(),
		AmountPaise: 4000, ReversesID: reversesID, Reason: reason, AppliedOn: appliedOn, CreatedAt: appliedOn, Author: member(),
		ReversedByID: reversedByID})
}

func TestNewReversal_Shape(t *testing.T) {
	t.Parallel()
	_, err := creditapplication.NewReversal(applied(newAppID(), ""), "undo", member(), now, now, newAppID())
	require.ErrorIs(t, err, creditapplication.ErrNotReversible, "a reversal is never reversed")
	_, err = creditapplication.NewReversal(applied("", newAppID()), "undo", member(), now, now, newAppID())
	require.ErrorIs(t, err, creditapplication.ErrAlreadyReversed)

	of := applied("", "")
	for name, reason := range map[string]string{"blank": "  \t", "empty": "", "too long": strings.Repeat("é", 501)} {
		_, err = creditapplication.NewReversal(of, reason, member(), now, now, newAppID())
		require.ErrorIs(t, err, creditapplication.ErrInvalid, name)
	}
	_, err = creditapplication.NewReversal(of, "undo", creditapplication.Author{}, now, now, newAppID())
	require.ErrorIs(t, err, creditapplication.ErrInvalid, "no author")
	_, err = creditapplication.NewReversal(of, "undo", member(), now, now, "r-1")
	require.ErrorIs(t, err, creditapplication.ErrInvalid, "an id that is no uuid")
	_, err = creditapplication.NewReversal(of, strings.Repeat("é", 500), member(), now, now, newAppID())
	require.NoError(t, err, "500 characters")

	by := member()
	id := newAppID()
	_, err = creditapplication.NewReversal(of, "undo", member(), time.Time{}, now, newAppID())
	require.ErrorIs(t, err, creditapplication.ErrInvalid, "no applied_on")

	// applied_on is the calendar date given (its wall-clock date); created_at is the instant, from another input
	appliedOn := time.Date(2026, 12, 16, 23, 30, 0, 0, time.FixedZone("IST", 5*3600+1800))
	at := time.Date(2026, 12, 18, 9, 15, 0, 0, time.UTC)
	b, err := creditapplication.NewReversal(of, "  applied to the wrong bill ", by, appliedOn, at, id)
	require.NoError(t, err)
	require.Len(t, b.Applications(), 1)
	r := b.Applications()[0]
	require.Equal(t, id, r.ID())
	require.Equal(t, of.ID(), r.ReversesID())
	require.Equal(t, of.TenantID(), r.TenantID())
	require.Equal(t, of.PartyID(), r.PartyID())
	require.Equal(t, of.SourceKind(), r.SourceKind())
	require.Equal(t, of.SourceID(), r.SourceID())
	require.Equal(t, of.TargetKind(), r.TargetKind())
	require.Equal(t, of.TargetID(), r.TargetID())
	require.Equal(t, of.AmountPaise(), r.AmountPaise())
	require.Equal(t, "applied to the wrong bill", r.Reason())
	require.Equal(t, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), r.AppliedOn(), "the business day the caller passes")
	require.Equal(t, at, r.CreatedAt(), "the instant the caller passes")
	require.Equal(t, by, r.Author())
	require.Equal(t, of.AmountPaise(), b.TotalPaise())

	evs := b.PullEvents()
	require.Len(t, evs, 1)
	ev, ok := evs[0].(creditapplication.Reversed)
	require.True(t, ok)
	require.Equal(t, creditapplication.Reversed{TenantID: of.TenantID(), ApplicationID: of.ID(), ReversalID: id, PartyID: of.PartyID(),
		SourceKind: of.SourceKind(), SourceID: of.SourceID(), TargetKind: of.TargetKind(), TargetID: of.TargetID(),
		AmountPaise: of.AmountPaise(), Reason: "applied to the wrong bill", At: at}, ev)
}

// A receipt cancelled after N applications reverses them in one batch: one insert, one refresh per document.
func TestNewReversals_OneBatch(t *testing.T) {
	t.Parallel()
	first := applied("", "")
	snap := func(a *creditapplication.Application, tenantID tenant.ID) *creditapplication.Application {
		return creditapplication.UnmarshalFromDB(creditapplication.Snapshot{ID: newAppID(), TenantID: tenantID, PartyID: a.PartyID(),
			SourceKind: a.SourceKind(), SourceID: a.SourceID(), TargetKind: creditapplication.TargetOpening, TargetID: newID(),
			AmountPaise: 2500, AppliedOn: appliedOn, CreatedAt: appliedOn, Author: member()})
	}
	second := snap(first, first.TenantID())
	reversedIn := func(tenantID tenant.ID) *creditapplication.Application {
		return creditapplication.UnmarshalFromDB(creditapplication.Snapshot{ID: newAppID(), TenantID: tenantID, PartyID: first.PartyID(),
			SourceKind: first.SourceKind(), SourceID: first.SourceID(), TargetKind: creditapplication.TargetOpening, TargetID: newID(),
			AmountPaise: 2500, AppliedOn: appliedOn, CreatedAt: appliedOn, Author: member(), ReversedByID: newAppID()})
	}

	_, err := creditapplication.NewReversals(nil, "undo", member(), now, now, newAppID)
	require.ErrorIs(t, err, creditapplication.ErrInvalid, "nothing to reverse")
	_, err = creditapplication.NewReversals([]*creditapplication.Application{first, snap(first, tenant.ID(newID()))}, "undo", member(), now, now, newAppID)
	require.ErrorIs(t, err, creditapplication.ErrInvalid, "two companies")
	_, err = creditapplication.NewReversals([]*creditapplication.Application{first, first}, "undo", member(), now, now, newAppID)
	require.ErrorIs(t, err, creditapplication.ErrInvalid, "one application twice")
	_, err = creditapplication.NewReversals([]*creditapplication.Application{first, reversedIn(first.TenantID())}, "undo", member(), now, now, newAppID)
	require.ErrorIs(t, err, creditapplication.ErrAlreadyReversed)

	by := member()
	b, err := creditapplication.NewReversals([]*creditapplication.Application{first, second}, " entered by mistake ", by, appliedOn, now, newAppID)
	require.NoError(t, err)
	apps := b.Applications()
	require.Len(t, apps, 2)
	require.Equal(t, first.ID(), apps[0].ReversesID())
	require.Equal(t, second.ID(), apps[1].ReversesID())
	require.NotEqual(t, apps[0].ID(), apps[1].ID())
	for _, r := range apps {
		require.Equal(t, "entered by mistake", r.Reason())
		require.Equal(t, by, r.Author())
	}
	require.Equal(t, first.AmountPaise()+second.AmountPaise(), b.TotalPaise())
	evs := b.PullEvents()
	require.Len(t, evs, 2)
	for i, e := range evs {
		ev, ok := e.(creditapplication.Reversed)
		require.True(t, ok)
		require.Equal(t, apps[i].ReversesID(), ev.ApplicationID)
		require.Equal(t, apps[i].ID(), ev.ReversalID)
	}
}

// The fake keeps the adapter's contract: one reversal per application, the live entries of a source, and
// ReversedByID on read.
func TestFakeRepository_OneReversalPerApplication(t *testing.T) {
	t.Parallel()
	repo := creditapplicationtest.NewFakeRepository()
	in := input(inv(6000), inv(4000))
	b, err := creditapplication.NewBatch(in)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), b))
	first, second := b.Applications()[0], b.Applications()[1]

	live, err := repo.ListLiveBySource(t.Context(), in.TenantID, in.SourceID)
	require.NoError(t, err)
	require.Len(t, live, 2)

	got, err := repo.GetByID(t.Context(), in.TenantID, first.ID())
	require.NoError(t, err)
	r1, err := creditapplication.NewReversal(got, "wrong bill", member(), now, now, newAppID())
	require.NoError(t, err)
	r2, err := creditapplication.NewReversal(got, "wrong bill again", member(), now, now, newAppID())
	require.NoError(t, err, "both read the application before either reversal was written")
	require.NoError(t, repo.Add(t.Context(), r1))
	require.ErrorIs(t, repo.Add(t.Context(), r2), creditapplication.ErrAlreadyReversed)
	require.Len(t, repo.Rows, 3, "the refused reversal wrote nothing")

	got, err = repo.GetByID(t.Context(), in.TenantID, first.ID())
	require.NoError(t, err)
	require.Equal(t, r1.Applications()[0].ID(), got.ReversedByID())
	live, err = repo.ListLiveBySource(t.Context(), in.TenantID, in.SourceID)
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, second.ID(), live[0].ID())

	_, err = repo.GetByID(t.Context(), tenant.ID(newID()), first.ID())
	require.ErrorIs(t, err, creditapplication.ErrNotFound, "another company's entry")
}

// Final review contract Minor 7: an input refusal names its field (fieldcheck.Error), so the port answers errors[field].
func TestNewBatch_RefusalsNameTheirField(t *testing.T) {
	t.Parallel()
	twice := inv(1000)
	for field, in := range map[string]creditapplication.NewInput{
		"applications":                 input(),
		"source_kind":                  func() creditapplication.NewInput { in := input(inv(1000)); in.SourceKind = "cash"; return in }(),
		"applications[0].target_kind":  input(creditapplication.Line{TargetKind: "order", TargetID: newID(), AmountPaise: 1000}),
		"applications[1].target_id":    input(twice, twice),
		"applications[0].amount_paise": input(inv(0)),
	} {
		_, err := creditapplication.NewBatch(in)
		require.ErrorIs(t, err, creditapplication.ErrInvalid, field)
		fe, ok := fieldcheck.Of(err)
		require.True(t, ok, "%s: %v", field, err)
		require.Equal(t, field, fe.Field)
	}
}

// A nil entry, first or later, is refused as nothing to reverse, never a panic (re-review N5).
func TestNewReversals_ANilEntryIsRefused(t *testing.T) {
	t.Parallel()
	first := applied("", "")
	for name, of := range map[string][]*creditapplication.Application{
		"first": {nil, first},
		"later": {first, nil},
		"only":  {nil},
	} {
		require.NotPanics(t, func() {
			_, err := creditapplication.NewReversals(of, "undo", member(), now, now, newAppID)
			require.ErrorIs(t, err, creditapplication.ErrInvalid, name)
		}, name)
	}
}
