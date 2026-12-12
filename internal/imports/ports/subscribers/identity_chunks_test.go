package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/app/command/commandtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
	"github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
)

type inlineUoW struct{}

func (inlineUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

var at = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func silentLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// newIngest is the subscribers' ingest over the in-memory fakes: the inbox's apply and the import log's
// record share the log's chunk ledger, the inline unit of work stands for the one tenant transaction.
func newIngest(repo *importlogtest.FakeRepository) subscribers.ChunkIngest {
	return newIngestOver(inlineUoW{}, repo, inboxtest.NewFakeRepository(), repo.Chunks())
}

func newIngestOver(uow pg.TenantUnitOfWork, repo *importlogtest.FakeRepository, rows inbox.Repository, ledger importlog.ChunkLedger) subscribers.ChunkIngest {
	apply := command.NewApplyChunkHandler(ledger, commandtest.NewFakeClaimedKeys(), rows, &commandtest.FakeOutbox{},
		func() time.Time { return at }, func() inbox.ID { return inbox.ID(uuid.NewString()) }, silentLog())
	return subscribers.NewChunkIngest(uow, apply, command.NewRecordChunkHandler(ledger, repo))
}

func newSub() (*subscribers.IdentityChunksSubscriber, *importlogtest.FakeRepository) {
	repo := importlogtest.NewFakeRepository()
	return subscribers.NewIdentityChunksSubscriber(newIngest(repo)), repo
}

func chunk(importID uuid.UUID, created, failed int, last bool, when time.Time) bulkimport.ChunkFacts {
	return bulkimport.ChunkFacts{ImportID: importID, ChunkID: uuid.New(), Kind: bulkimport.KindUsers, FileName: "team.csv",
		OperatorPersonID: uuid.New(), Created: created, Failed: failed, LastChunk: last, At: when}
}

// Both identity chunk events land in the import's one log line: the committed chunks add the
// members they created, a redelivered event adds nothing, the refusal (and its redelivery) adds its
// failed rows once and stops the import.
func TestIdentityChunks_RecordEachChunkOnce(t *testing.T) {
	t.Parallel()
	sub, repo := newSub()
	tid, importID := uuid.New(), uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	c1 := &identityevents.MembersImportedV1{ChunkFacts: chunk(importID, 500, 0, false, at), TenantIDClaim: tid}
	c2 := &identityevents.MembersImportedV1{ChunkFacts: chunk(importID, 500, 0, false, at.Add(time.Minute)), TenantIDClaim: tid}
	refusal := &identityevents.MemberImportRefusedV1{ChunkFacts: chunk(importID, 0, 7, false, at.Add(2*time.Minute)), TenantIDClaim: tid}
	for _, step := range []func() error{
		func() error { return sub.HandleMembersImported(ctx, c1) },
		func() error { return sub.HandleMembersImported(ctx, c2) },
		func() error { return sub.HandleMembersImported(ctx, c2) },
		func() error { return sub.HandleMemberImportRefused(ctx, refusal) },
		func() error { return sub.HandleMemberImportRefused(ctx, refusal) },
	} {
		if err := step(); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	e, err := repo.GetByID(t.Context(), tenant.ID(tid.String()), importlog.ID(importID.String()))
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if e.Created() != 1000 || e.Failed() != 7 || e.Status() != importlog.StatusStopped || e.Actor().OperatorPersonID.IsZero() {
		t.Fatalf("entry = created %d failed %d %s actor %+v; want 1000, 7, stopped, the operator", e.Created(), e.Failed(), e.Status(), e.Actor())
	}
}

// The envelope's tenant decides; an event that names another tenant, or a malformed one, is refused
// for good (never retried) and records nothing.
func TestIdentityChunks_RefuseWhatCannotBeRecorded(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	cases := map[string]func(*subscribers.IdentityChunksSubscriber) error{
		"another tenant": func(s *subscribers.IdentityChunksSubscriber) error {
			return s.HandleMembersImported(ctx, &identityevents.MembersImportedV1{ChunkFacts: chunk(uuid.New(), 1, 0, false, at), TenantIDClaim: uuid.New()})
		},
		"no envelope": func(s *subscribers.IdentityChunksSubscriber) error {
			return s.HandleMemberImportRefused(t.Context(), &identityevents.MemberImportRefusedV1{ChunkFacts: chunk(uuid.New(), 0, 1, false, at), TenantIDClaim: tid})
		},
		"no import id": func(s *subscribers.IdentityChunksSubscriber) error {
			f := chunk(uuid.Nil, 1, 0, false, at)
			return s.HandleMembersImported(ctx, &identityevents.MembersImportedV1{ChunkFacts: f, TenantIDClaim: tid})
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sub, repo := newSub()
			err := run(sub)
			if err == nil || !messaging.IsNonRetryable(err) {
				t.Fatalf("err = %v, want a non-retryable refusal", err)
			}
			if repo.ChunkCount() != 0 {
				t.Fatalf("recorded %d chunks", repo.ChunkCount())
			}
		})
	}
}

func TestIdentityChunks_HandlersAreNamedAndReplaySafe(t *testing.T) {
	t.Parallel()
	sub, _ := newSub()
	hs := subscribers.Handlers(sub)
	if len(hs) != 2 || hs[0].HandlerName() != "imports.subscribers.MembersImported" || hs[1].HandlerName() != "imports.subscribers.MemberImportRefused" {
		t.Fatalf("handlers = %v", hs)
	}
	if got := messaging.ReplaySafeHandlerNames(hs); len(got) != 2 {
		t.Fatalf("replay-safe handlers = %v, want both", got)
	}
	if subscribers.Handlers(nil) != nil {
		t.Fatal("a nil subscriber registers no handler")
	}
}
