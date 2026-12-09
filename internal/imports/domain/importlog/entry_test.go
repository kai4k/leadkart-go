package importlog_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

var (
	t0       = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tenantA  = tenant.ID("0190a000-0000-7000-8000-00000000000a")
	importA  = importlog.ID("0190b000-0000-7000-8000-000000000001")
	actorA   = importlog.Actor{MembershipID: membership.ID("0190a000-0000-7000-8000-0000000000aa")}
	fileName = "team.xlsx"
)

func committed(id string, created int, at time.Time, last bool) importlog.Chunk {
	return importlog.Chunk{ID: id, Committed: true, Created: created, Last: last, At: at}
}

func refused(id string, failed int, at time.Time) importlog.Chunk {
	return importlog.Chunk{ID: id, Failed: failed, At: at}
}

func newEntry(t *testing.T, first importlog.Chunk) *importlog.Entry {
	t.Helper()
	e, err := importlog.New(tenantA, importA, "users", fileName, actorA, first)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

func requireLine(t *testing.T, e *importlog.Entry, created, failed int, status importlog.Status) {
	t.Helper()
	if e.Created() != created || e.Failed() != failed || e.Status() != status {
		t.Fatalf("entry = created %d, failed %d, %s; want created %d, failed %d, %s",
			e.Created(), e.Failed(), e.Status(), created, failed, status)
	}
}

func TestEntry_RecordsChunks(t *testing.T) {
	t.Parallel()
	e := newEntry(t, committed("c1", 500, t0, false))
	requireLine(t, e, 500, 0, importlog.StatusRunning)
	if !e.StartedAt().Equal(t0) || !e.UpdatedAt().Equal(t0) {
		t.Fatalf("started %v, updated %v; want both %v", e.StartedAt(), e.UpdatedAt(), t0)
	}

	e.Record(refused("c2", 3, t0.Add(time.Minute)))
	requireLine(t, e, 500, 3, importlog.StatusStopped)

	// "Re-check and continue": a committed chunk after a stop runs the import again.
	e.Record(committed("c3", 300, t0.Add(2*time.Minute), false))
	requireLine(t, e, 800, 3, importlog.StatusRunning)

	e.Record(committed("c4", 100, t0.Add(3*time.Minute), true))
	requireLine(t, e, 900, 3, importlog.StatusDone)
	if !e.UpdatedAt().Equal(t0.Add(3*time.Minute)) || !e.StartedAt().Equal(t0) {
		t.Fatalf("started %v, updated %v", e.StartedAt(), e.UpdatedAt())
	}
}

// Events arrive at least once and in no promised order: a chunk older than the newest one recorded
// adds its counts but never moves the status back (a late commit cannot reopen a stopped or finished
// import), and the start is the earliest chunk seen.
func TestEntry_ALateChunkAddsItsCountsOnly(t *testing.T) {
	t.Parallel()
	e := newEntry(t, committed("c2", 200, t0.Add(time.Minute), true))
	requireLine(t, e, 200, 0, importlog.StatusDone)

	e.Record(committed("c1", 500, t0, false))
	requireLine(t, e, 700, 0, importlog.StatusDone)
	if !e.StartedAt().Equal(t0) || !e.UpdatedAt().Equal(t0.Add(time.Minute)) {
		t.Fatalf("started %v, updated %v; want %v and %v", e.StartedAt(), e.UpdatedAt(), t0, t0.Add(time.Minute))
	}

	s := newEntry(t, refused("r", 4, t0.Add(time.Minute)))
	s.Record(committed("c0", 500, t0, false))
	requireLine(t, s, 500, 4, importlog.StatusStopped)
}

func TestEntry_StaleRunningReadsStopped(t *testing.T) {
	t.Parallel()
	e := newEntry(t, committed("c1", 10, t0, false))
	if got := e.StatusAt(t0.Add(29 * time.Minute)); got != importlog.StatusRunning {
		t.Fatalf("29 min idle: %s, want running", got)
	}
	if got := e.StatusAt(t0.Add(31 * time.Minute)); got != importlog.StatusStopped {
		t.Fatalf("31 min idle: %s, want stopped", got)
	}
	if importlog.StaleAfter != 30*time.Minute {
		t.Fatalf("StaleAfter = %v", importlog.StaleAfter)
	}
	done := newEntry(t, committed("c1", 10, t0, true))
	if got := done.StatusAt(t0.Add(48 * time.Hour)); got != importlog.StatusDone {
		t.Fatalf("a finished import read %s a day later", got)
	}
}

func TestNew_Invariants(t *testing.T) {
	t.Parallel()
	ok := committed("c1", 1, t0, false)
	cases := []struct {
		name   string
		tenant tenant.ID
		id     importlog.ID
		kind   string
		file   string
		actor  importlog.Actor
		first  importlog.Chunk
	}{
		{"no tenant", "", importA, "users", fileName, actorA, ok},
		{"no id", tenantA, "", "users", fileName, actorA, ok},
		{"no kind", tenantA, importA, "", fileName, actorA, ok},
		{"blank file name", tenantA, importA, "users", "  ", actorA, ok},
		{"file name too long", tenantA, importA, "users", strings.Repeat("é", importlog.MaxFileNameRunes+1), actorA, ok},
		{"both actors", tenantA, importA, "users", fileName, importlog.Actor{MembershipID: "m", OperatorPersonID: "p"}, ok},
		{"no chunk id", tenantA, importA, "users", fileName, actorA, committed("", 1, t0, false)},
		{"no time", tenantA, importA, "users", fileName, actorA, committed("c1", 1, time.Time{}, false)},
		{"negative count", tenantA, importA, "users", fileName, actorA, refused("c1", -1, t0)},
		{"a refused chunk that created", tenantA, importA, "users", fileName, actorA, importlog.Chunk{ID: "c1", Created: 1, Failed: 1, At: t0}},
		{"a retry chunk that failed", tenantA, importA, "users", fileName, actorA, importlog.Chunk{ID: "c1", Committed: true, Retry: true, Failed: 1, At: t0}},
		{"a refused retry", tenantA, importA, "users", fileName, actorA, importlog.Chunk{ID: "c1", Retry: true, At: t0}},
		{"more incomplete than created", tenantA, importA, "users", fileName, actorA, importlog.Chunk{ID: "c1", Committed: true, Created: 1, Incomplete: 2, At: t0}},
		{"negative already there", tenantA, importA, "users", fileName, actorA, importlog.Chunk{ID: "c1", Committed: true, AlreadyThere: -1, At: t0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := importlog.New(tc.tenant, tc.id, tc.kind, tc.file, tc.actor, tc.first); !errors.Is(err, importlog.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
	// LeadKart staff inside the operator scope, and the longest file name, are fine.
	staff := importlog.Actor{OperatorPersonID: "0190a000-0000-7000-8000-0000000000ff"}
	if _, err := importlog.New(tenantA, importA, "users", strings.Repeat("é", importlog.MaxFileNameRunes), staff, ok); err != nil {
		t.Fatalf("staff import: %v", err)
	}
}

func TestChunk_Valid(t *testing.T) {
	t.Parallel()
	if err := committed("c1", 0, t0, true).Validate(); err != nil {
		t.Fatalf("an empty committed last chunk: %v", err)
	}
	if err := refused("c1", 2, t0).Validate(); err != nil {
		t.Fatalf("a refusal: %v", err)
	}
	if err := refused("c1", 2, t0.In(time.FixedZone("IST", 19800))).Validate(); err != nil {
		t.Fatalf("a non-UTC time: %v", err)
	}
}

func TestUnmarshalFromDB_RoundTrips(t *testing.T) {
	t.Parallel()
	e := importlog.UnmarshalFromDB(tenantA, importA, "users", fileName, actorA, t0, t0.Add(time.Minute), 7, 2, importlog.StatusStopped)
	if e.ID() != importA || e.TenantID() != tenantA || e.Kind() != "users" || e.FileName() != fileName || e.Actor() != actorA ||
		!e.StartedAt().Equal(t0) || !e.UpdatedAt().Equal(t0.Add(time.Minute)) {
		t.Fatalf("entry = %+v", e)
	}
	requireLine(t, e, 7, 2, importlog.StatusStopped)
}

// A per-row kind's commit lands its good rows and holds its to-fix rows in the inbox: the chunk counts
// created (incomplete included) and failed (the to-fix rows), and the import keeps running.
func TestEntry_CommittedPerRowChunkCountsToFix(t *testing.T) {
	t.Parallel()
	e := newEntry(t, importlog.Chunk{ID: "c1", Committed: true, Created: 8, Incomplete: 3, AlreadyThere: 1, Failed: 2, At: t0})
	requireLine(t, e, 8, 2, importlog.StatusRunning)

	e.Record(importlog.Chunk{ID: "c2", Committed: true, Created: 4, Failed: 1, Last: true, At: t0.Add(time.Minute)})
	requireLine(t, e, 12, 3, importlog.StatusDone)
}

// A retry from the inbox moves the rows that left it (created, or already there) out of failed; it
// never moves the status or the newest chunk's time, whenever it arrives.
func TestEntry_RetryChunkMovesFailedToCreatedAndKeepsStatus(t *testing.T) {
	t.Parallel()
	e := newEntry(t, importlog.Chunk{ID: "c1", Committed: true, Created: 5, Failed: 2, Last: true, At: t0})
	requireLine(t, e, 5, 2, importlog.StatusDone)

	later := t0.Add(time.Hour)
	e.Record(importlog.Chunk{ID: "r1", Committed: true, Retry: true, Created: 1, At: later})
	requireLine(t, e, 6, 1, importlog.StatusDone)
	if !e.UpdatedAt().Equal(t0) {
		t.Fatalf("updated %v; a retry never moves it from %v", e.UpdatedAt(), t0)
	}
	e.Record(importlog.Chunk{ID: "r2", Committed: true, Retry: true, AlreadyThere: 1, At: later})
	requireLine(t, e, 6, 0, importlog.StatusDone)

	// failed never goes below zero
	e.Record(importlog.Chunk{ID: "r3", Committed: true, Retry: true, Created: 1, At: later})
	requireLine(t, e, 7, 0, importlog.StatusDone)

	// a running import stays running, at its newest chunk's time
	s := newEntry(t, importlog.Chunk{ID: "c1", Committed: true, Created: 5, Failed: 2, At: t0})
	s.Record(importlog.Chunk{ID: "r1", Committed: true, Retry: true, Created: 2, At: later})
	requireLine(t, s, 7, 0, importlog.StatusRunning)
	if !s.UpdatedAt().Equal(t0) {
		t.Fatalf("updated %v; want %v", s.UpdatedAt(), t0)
	}
}

// A retry is the first event of its import to arrive: the line opens done with the retry's created,
// and the import's own chunks then add their counts.
func TestNew_FromARetryChunk(t *testing.T) {
	t.Parallel()
	e := newEntry(t, importlog.Chunk{ID: "r1", Committed: true, Retry: true, Created: 1, At: t0.Add(time.Hour)})
	requireLine(t, e, 1, 0, importlog.StatusDone)
	e.Record(importlog.Chunk{ID: "c1", Committed: true, Created: 5, Failed: 2, Last: true, At: t0})
	requireLine(t, e, 6, 2, importlog.StatusDone)
	if !e.StartedAt().Equal(t0) {
		t.Fatalf("started %v; want %v", e.StartedAt(), t0)
	}
}

// An imported record's author is completeness.CheckAuthor's: exactly one of a member or an operator
// person, each a UUID.
func TestActor_CheckAuthor(t *testing.T) {
	t.Parallel()
	staff := importlog.PersonID("0190a000-0000-7000-8000-0000000000bb")
	for name, tc := range map[string]struct {
		a  importlog.Actor
		ok bool
	}{
		"a member":               {actorA, true},
		"an operator":            {importlog.Actor{OperatorPersonID: staff}, true},
		"neither":                {importlog.Actor{}, false},
		"both (never stored)":    {importlog.Actor{MembershipID: actorA.MembershipID, OperatorPersonID: staff}, false},
		"an operator not a uuid": {importlog.Actor{OperatorPersonID: "staff-1"}, false},
		"a member not a uuid":    {importlog.Actor{MembershipID: "m-1"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := tc.a.CheckAuthor()
			if tc.ok != (err == nil) || (err != nil && !errors.Is(err, completeness.ErrAuthor)) {
				t.Fatalf("CheckAuthor() = %v, want ok=%v (else completeness.ErrAuthor)", err, tc.ok)
			}
		})
	}
}
