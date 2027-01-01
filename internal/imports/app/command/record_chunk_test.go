package command_test

import (
	"io"
	"log/slog"

	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/imports/app/command/commandtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
	"github.com/stretchr/testify/require"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

var (
	at       = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tenantA  = tenancy.ID("0190a000-0000-7000-8000-00000000000a")
	importID = uuid.MustParse("0190b000-0000-7000-8000-000000000001")
	actor    = uuid.MustParse("0190a000-0000-7000-8000-0000000000aa")
)

// tenantUoW runs fn inline and counts the units of work; it records the tenant each was opened for.
type tenantUoW struct{ tenants *[]string }

func (u tenantUoW) WithinTenantTx(ctx context.Context, tenantID tenancy.ID, fn func(context.Context) error) error {
	*u.tenants = append(*u.tenants, tenantID.String())
	return fn(ctx)
}

type rig struct {
	entries *importlogtest.FakeRepository
	outbox  *commandtest.FakeOutbox
}

func newRig() *rig {
	return &rig{entries: importlogtest.NewFakeRepository(), outbox: &commandtest.FakeOutbox{}}
}

func (r *rig) handler() command.RecordChunkHandler {
	return command.NewRecordChunkHandler(r.entries.Chunks(), r.entries, r.outbox)
}

func facts(chunk uuid.UUID, created, failed int, last bool, when time.Time) bulkimport.ChunkFacts {
	return bulkimport.ChunkFacts{ImportID: importID, ChunkID: chunk, Kind: bulkimport.KindUsers, FileName: "team.xlsx",
		ActorMembershipID: actor, Created: created, Failed: failed, LastChunk: last, At: when}
}

func (r *rig) entry(t *testing.T) *importlog.Entry {
	t.Helper()
	e, err := r.entries.GetByID(t.Context(), tenantA, importlog.ID(importID.String()))
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return e
}

func TestRecordChunk_FirstChunkCreatesTheEntry(t *testing.T) {
	t.Parallel()
	r := newRig()
	if err := r.handler().Handle(t.Context(), command.ChunkOutcome{Facts: facts(uuid.New(), 500, 0, false, at), TenantID: tenantA, Committed: true}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	e := r.entry(t)
	if e.Kind() != "users" || e.FileName() != "team.xlsx" || e.Actor().MembershipID.String() != actor.String() || !e.Actor().OperatorPersonID.IsZero() ||
		e.Created() != 500 || e.Failed() != 0 || e.Status() != importlog.StatusRunning || !e.StartedAt().Equal(at) || e.TenantID() != tenantA {
		t.Fatalf("entry = %+v", e)
	}
}

func TestRecordChunk_SameChunkTwiceIsNoop(t *testing.T) {
	t.Parallel()
	r := newRig()
	h := r.handler()
	first := command.ChunkOutcome{Facts: facts(uuid.New(), 500, 0, false, at), TenantID: tenantA, Committed: true}
	refusal := command.ChunkOutcome{Facts: facts(uuid.New(), 0, 3, false, at.Add(time.Minute)), TenantID: tenantA}
	for _, o := range []command.ChunkOutcome{first, first, refusal, refusal} {
		if err := h.Handle(t.Context(), o); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}
	e := r.entry(t)
	if e.Created() != 500 || e.Failed() != 3 || e.Status() != importlog.StatusStopped {
		t.Fatalf("entry = created %d failed %d %s; want 500, 3, stopped (each chunk once)", e.Created(), e.Failed(), e.Status())
	}
	if n := r.entries.ChunkCount(); n != 2 {
		t.Fatalf("ledger holds %d chunks, want 2", n)
	}
}

// A retried refused commit (same X-Command-Id; the idempotency middleware replays only 2xx) emits a
// second refusal event. Its chunk id is derived from the command id (bulkimport.RefusalChunkID), so
// the two refusal events are the same chunk to the log and count once.
func TestRecordChunk_ARetriedRefusalCountsOnce(t *testing.T) {
	t.Parallel()
	r := newRig()
	h := r.handler()
	commandID := uuid.New()
	refusalID := bulkimport.RefusalChunkID(uuid.MustParse(tenantA.String()), importID, commandID)
	first := command.ChunkOutcome{Facts: facts(refusalID, 0, 3, false, at), TenantID: tenantA}
	retried := command.ChunkOutcome{Facts: facts(refusalID, 0, 3, false, at.Add(2*time.Second)), TenantID: tenantA}
	for _, o := range []command.ChunkOutcome{first, retried} {
		if err := h.Handle(t.Context(), o); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}
	if e := r.entry(t); e.Failed() != 3 || e.Status() != importlog.StatusStopped || !e.UpdatedAt().Equal(at) {
		t.Fatalf("entry = failed %d %s updated %v; want 3 stopped at the first refusal", e.Failed(), e.Status(), e.UpdatedAt())
	}
}

func TestRecordChunk_CommittedLastChunkIsDone(t *testing.T) {
	t.Parallel()
	r := newRig()
	h := r.handler()
	steps := []command.ChunkOutcome{
		{Facts: facts(uuid.New(), 500, 0, false, at), TenantID: tenantA, Committed: true},
		{Facts: facts(uuid.New(), 0, 2, false, at.Add(time.Minute)), TenantID: tenantA},
		{Facts: facts(uuid.New(), 400, 0, true, at.Add(2*time.Minute)), TenantID: tenantA, Committed: true},
	}
	for _, o := range steps {
		if err := h.Handle(t.Context(), o); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}
	if e := r.entry(t); e.Created() != 900 || e.Failed() != 2 || e.Status() != importlog.StatusDone {
		t.Fatalf("entry = created %d failed %d %s; want 900, 2, done", e.Created(), e.Failed(), e.Status())
	}
}

func TestRecordChunk_MalformedFactsAreRefused(t *testing.T) {
	t.Parallel()
	good := facts(uuid.New(), 1, 0, false, at)
	cases := map[string]command.ChunkOutcome{
		"no tenant":         {Facts: good, Committed: true},
		"no import id":      {Facts: func() bulkimport.ChunkFacts { f := good; f.ImportID = uuid.Nil; return f }(), TenantID: tenantA, Committed: true},
		"no chunk id":       {Facts: func() bulkimport.ChunkFacts { f := good; f.ChunkID = uuid.Nil; return f }(), TenantID: tenantA, Committed: true},
		"unknown kind":      {Facts: func() bulkimport.ChunkFacts { f := good; f.Kind = "staff"; return f }(), TenantID: tenantA, Committed: true},
		"refused created":   {Facts: good, TenantID: tenantA},
		"retry that failed": {Facts: func() bulkimport.ChunkFacts { f := good; f.Retry, f.Failed = true, 1; return f }(), TenantID: tenantA, Committed: true},
	}
	for name, o := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig()
			if err := r.handler().Handle(t.Context(), o); !errors.Is(err, command.ErrMalformedChunk) {
				t.Fatalf("err = %v, want ErrMalformedChunk", err)
			}
			if r.entries.ChunkCount() != 0 {
				t.Fatalf("a malformed chunk recorded %d chunks", r.entries.ChunkCount())
			}
		})
	}
}

func TestRecordChunk_TheFileNameBoundIsTheContracts(t *testing.T) {
	t.Parallel()
	if importlog.MaxFileNameRunes != bulkimport.MaxFileNameRunes {
		t.Fatalf("importlog.MaxFileNameRunes = %d, bulkimport.MaxFileNameRunes = %d", importlog.MaxFileNameRunes, bulkimport.MaxFileNameRunes)
	}
}

// A per-row kind's commit counts its to-fix rows as failed and keeps running; a retry from the inbox
// moves its rows out of failed and leaves the status and the newest time alone.
func TestRecordChunk_PerRowCommitAndRetry(t *testing.T) {
	t.Parallel()
	r := newRig()
	h := r.handler()
	commit := facts(uuid.New(), 8, 2, true, at)
	commit.Kind, commit.Incomplete, commit.AlreadyThere = bulkimport.KindBatches, 3, 1
	retry := facts(uuid.New(), 1, 0, false, at.Add(time.Hour))
	retry.Kind, retry.Retry = bulkimport.KindBatches, true
	for _, o := range []command.ChunkOutcome{{Facts: commit, TenantID: tenantA, Committed: true}, {Facts: retry, TenantID: tenantA, Committed: true}} {
		if err := h.Handle(t.Context(), o); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}
	if e := r.entry(t); e.Kind() != "batches" || e.Created() != 9 || e.Failed() != 1 || e.Status() != importlog.StatusDone || !e.UpdatedAt().Equal(at) {
		t.Fatalf("entry = %s created %d failed %d %s updated %v; want batches, 9, 1, done at %v", e.Kind(), e.Created(), e.Failed(), e.Status(), e.UpdatedAt(), at)
	}
}

// The record and the inbox's apply share one chunk ledger: the apply reads it and leaves it alone, the
// record writes it, so the chunk is applied once and recorded once, whichever runs again.
func TestRecordChunk_SharesTheChunkLedger(t *testing.T) {
	t.Parallel()
	r := newRig()
	rows := inboxtest.NewFakeRepository()
	apply := command.NewApplyChunkHandler(r.entries.Chunks(), commandtest.NewFakeClaimedKeys(), rows, &commandtest.FakeOutbox{},
		func() time.Time { return at }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	f := facts(uuid.New(), 0, 1, false, at)
	f.Kind = bulkimport.KindProducts
	f.Failed = 1
	f.Holds = []bulkimport.Held{held("P1", `{"source_key":"P1"}`)}

	_, err := apply.Handle(t.Context(), command.ApplyChunk{TenantID: tenantA, Kind: f.Kind, Facts: f})
	require.NoError(t, err)
	require.Zero(t, r.entries.ChunkCount(), "the apply does not write the ledger")
	require.NoError(t, r.handler().Handle(t.Context(), command.ChunkOutcome{Facts: f, TenantID: tenantA, Committed: true}))
	require.Equal(t, 1, r.entries.ChunkCount())

	f.Holds = append(f.Holds, held("P2", `{"source_key":"P2"}`))
	_, err = apply.Handle(t.Context(), command.ApplyChunk{TenantID: tenantA, Kind: f.Kind, Facts: f})
	require.NoError(t, err)
	require.NoError(t, r.handler().Handle(t.Context(), command.ChunkOutcome{Facts: f, TenantID: tenantA, Committed: true}))
	require.Equal(t, 1, rows.Len(), "the redelivered chunk applied nothing more")
	require.Equal(t, 1, r.entries.ChunkCount())
	require.Equal(t, 1, r.entry(t).Failed(), "and recorded nothing more")
}

func TestRecordChunk_TheLastCommittedChunkAnnouncesTheFinishedImportOnce(t *testing.T) {
	t.Parallel()
	r := newRig()
	h := r.handler()
	first := command.ChunkOutcome{Facts: facts(uuid.New(), 500, 0, false, at), TenantID: tenantA, Committed: true}
	last := command.ChunkOutcome{Facts: facts(uuid.New(), 12, 0, true, at.Add(time.Minute)), TenantID: tenantA, Committed: true}
	for _, o := range []command.ChunkOutcome{first, last, last} {
		require.NoError(t, h.Handle(t.Context(), o))
	}
	require.Equal(t, []integrationevents.Event{integrationevents.ImportFinishedV1{
		TenantIDClaim: uuid.MustParse(tenantA.String()), ImportID: importID, Kind: "users", FileName: "team.xlsx",
		ActorMembershipID: actor, OccurredAtUTC: at.Add(time.Minute),
	}}, r.outbox.Events)
}
